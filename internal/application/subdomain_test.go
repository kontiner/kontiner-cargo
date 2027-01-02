package application

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/kontiner/kontiner-cargo/internal/operation"
	"github.com/kontiner/kontiner-cargo/internal/store"
	"github.com/kontiner/kontiner-cargo/internal/tenant"
)

func TestCheckDomain(t *testing.T) {
	for _, s := range []string{"apps.example.com", "a-b.example.co", "xn--bcher-kva.example"} {
		if err := CheckDomain(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for _, s := range []string{"", "example", "Apps.example.com", "https://apps.example.com", "*.apps.example.com", "apps.example.com.", ".example.com", "a..com",
		"-a.example.com", "a-.example.com", "10.0.0.12", "apps.example.com:443", "apps.example.com/", "apps.example.com\n", strings.Repeat("a", 64) + ".com",
		strings.Repeat("abc.", 47) + "com"} {
		if CheckDomain(s) == nil {
			t.Errorf("%q is accepted", s)
		}
	}
}

func TestSubdomainIsOneLabel(t *testing.T) {
	long := strings.Repeat("a", 30)
	for _, x := range [][5]string{
		{"shop", "production", "web", "abc234", "shop-web-abc234"},
		{"shop", "staging", "web", "abc234", "shop-web-staging-abc234"},
		{"xn--bcher-kva", "production", "web", "abc23", "xn-bcher-kva-web-abc23"},
		{"a---b", "d--e", "c", "abc23", "a-b-c-d-e-abc23"},
		{long, "production", long, "abc234", long + "-" + long[:25] + "-abc234"},
		{long, "production", strings.Repeat("a", 24) + "-b", "abc234", long + "-" + long[:24] + "-abc234"},
		{long, "staging", long, "abc234", long + "-" + long[:17] + "-staging-abc234"},
		{long, long, long, "abc234", long[:25] + "-" + long + "-abc234"},
	} {
		if got := subdomain(Environment{"acme", x[0], x[1]}, x[2], x[3]); got != x[4] || len(got) > 63 {
			t.Errorf("%q: got %q", x, got)
		}
	}
}

var public = func(s Settings) Settings { s.Public = true; return s }(Defaults)

// publish makes the application web public, or private.
func (f fixture) publish(on bool) (a Application) {
	f.Helper()
	f.do(func(tx pgx.Tx) (err error) {
		a, err = Update(context.Background(), tx, nil, f.env, "web", func(s *Settings) error { s.Public = on; return nil })
		return err
	})
	return a
}

// create makes a public application.
func (f fixture) create(e Environment, name string) (a Application) {
	f.Helper()
	f.do(func(tx pgx.Tx) (err error) {
		a, err = Create(context.Background(), tx, nil, e, name, public, Install{})
		return err
	})
	return a
}

func (f fixture) environment(e Environment) Environment {
	f.Helper()
	ctx := context.Background()
	if _, err := f.db.Exec(ctx, "INSERT INTO projects (tenant, name) VALUES ($1, $2) ON CONFLICT DO NOTHING", e.Tenant, e.Project); err != nil {
		f.Fatal(err)
	}
	if _, err := f.db.Exec(ctx, "INSERT INTO environments (tenant, project, name) VALUES ($1, $2, $3)", e.Tenant, e.Project, e.Name); err != nil {
		f.Fatal(err)
	}
	return e
}

func TestSubdomains(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	domain := func(s string) {
		t.Helper()
		if err := SetDomain(ctx, f.db, s); err != nil {
			t.Fatal(err)
		}
	}
	host := func(want string) {
		t.Helper()
		f.wait(f.deploy(image("a")), operation.Succeeded)
		m := f.fake.Manifest(f.app().box)
		if want == "" && strings.Contains(m, "Ingress") || want != "" && !strings.Contains(m, "host: "+want+"\n") {
			t.Errorf("want %q in\n%s", want, m)
		}
	}
	names := func() (n int) {
		t.Helper()
		if err := f.db.QueryRow(ctx, "SELECT count(*) FROM subdomains").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// It is private, and takes no name, until somebody asks.
	domain("apps.example.com")
	host("")
	f.publish(false) // a change that asks for none
	if a := f.app(); a.Public || a.URL != "" || names() != 0 {
		t.Errorf("private: %+v, %d names", a, names())
	}
	domain("")
	if a := f.publish(true); !a.Public || a.URL != "" {
		t.Errorf("without a domain: %+v", a)
	}
	host("")
	domain("apps.example.com")
	random := regexp.MustCompile(`^https://shop-web-[a-z2-7]{5}\.apps\.example\.com$`)
	url := f.app().URL
	if !random.MatchString(url) {
		t.Errorf("got %q", url)
	}
	label := strings.TrimSuffix(strings.TrimPrefix(url, "https://"), ".apps.example.com")
	host(label + ".apps.example.com")
	first := f.app().Current
	f.wait(f.deploy(image("b")), operation.Succeeded)
	if a := f.publish(false); a.Public || a.URL != "" {
		t.Errorf("private again: %+v", a)
	}
	host("")
	// What it was at that time does not matter.
	f.wait(f.deploy(image("b")), operation.Succeeded)
	f.do(func(tx pgx.Tx) error {
		d, err := Rollback(ctx, tx, f.env, "web", first.ID)
		first = &d
		return err
	})
	f.wait(*first, operation.Succeeded)
	if m := f.fake.Manifest(f.app().box); strings.Contains(m, "Ingress") {
		t.Errorf("a rollback made it public:\n%s", m)
	}
	if a := f.publish(true); a.URL != url || names() != 1 {
		t.Errorf("public again: %q, %d names", a.URL, names())
	}
	host(label + ".apps.example.com")
	domain("other.example.com") // from the next deployment on
	host(label + ".other.example.com")
	domain("")
	host("")
	domain("apps.example.com")

	if a := f.create(f.environment(Environment{"acme", "shop", "staging"}), "web"); !regexp.MustCompile(`^https://shop-web-staging-[a-z2-7]{5}\.apps\.example\.com$`).MatchString(a.URL) {
		t.Errorf("another environment: %q", a.URL)
	}
	if _, err := tenant.Create(ctx, f.db, "other", ""); err != nil {
		t.Fatal(err)
	}
	other := f.environment(Environment{"other", "shop", "production"})
	if a := f.create(other, "web"); !random.MatchString(a.URL) {
		t.Errorf("another tenant: %q", a.URL)
	}

	// A deleted one leaves its name to its tenant.
	if _, err := f.db.Exec(ctx, "DELETE FROM deployments"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(ctx, "DELETE FROM applications"); err != nil {
		t.Fatal(err)
	}
	if a := f.create(other, "web"); !random.MatchString(a.URL) {
		t.Errorf("another tenant took it over: %q", a.URL)
	}
	if a := f.create(f.env, "web"); !random.MatchString(a.URL) || a.URL == url {
		t.Errorf("made again: %q", a.URL)
	}
}

func TestCheckSubdomain(t *testing.T) {
	for _, s := range []string{"abc", "my-shop", "a-1", "123", strings.Repeat("a", 63)} {
		if err := checkSubdomain(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for _, s := range []string{"", "ab", "My-shop", "-shop", "shop-", "a--b", "xn--bcher-kva", "a.b", "a_b", "shop\n", "www", "admin", strings.Repeat("a", 64)} {
		if checkSubdomain(s) == nil {
			t.Errorf("%q is accepted", s)
		}
	}
}

func TestChangeSubdomain(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	if err := SetDomain(ctx, f.db, "apps.example.com"); err != nil {
		t.Fatal(err)
	}
	change := func(e Environment, name, to string) (a Application, err error) {
		t.Helper()
		err = pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error { a, err = ChangeSubdomain(ctx, tx, e, name, to); return err })
		return a, err
	}
	first := f.publish(true).URL
	label := strings.TrimSuffix(strings.TrimPrefix(first, "https://"), ".apps.example.com")
	f.wait(f.deploy(image("a")), operation.Succeeded)
	for range 2 { // the same name again changes nothing
		if a, err := change(f.env, "web", "my-shop"); err != nil || a.URL != "https://my-shop.apps.example.com" || a.Current == nil {
			t.Fatalf("got %+v, %v", a, err)
		}
	}
	if m := f.fake.Manifest(f.app().box); !strings.Contains(m, "host: "+label+".apps.example.com\n") {
		t.Errorf("it moved before a deployment:\n%s", m)
	}
	f.wait(f.deploy(image("a")), operation.Succeeded)
	if m := f.fake.Manifest(f.app().box); !strings.Contains(m, "host: my-shop.apps.example.com\n") || strings.Contains(m, label) {
		t.Errorf("after a deployment:\n%s", m)
	}

	// Names of another application, and of another tenant, also one that it left.
	f.create(f.env, "two")
	if _, err := change(f.env, "two", "my-shop"); !errors.Is(err, store.ErrExists) {
		t.Errorf("in use: %v", err)
	}
	if _, err := tenant.Create(ctx, f.db, "other", ""); err != nil {
		t.Fatal(err)
	}
	other := f.environment(Environment{"other", "shop", "production"})
	f.create(other, "web")
	for _, name := range []string{"my-shop", label} {
		if _, err := change(other, "web", name); !errors.Is(err, store.ErrExists) {
			t.Errorf("%s of another tenant: %v", name, err)
		}
	}
	if _, err := change(f.env, "web", "www"); err == nil {
		t.Error("a reserved name is accepted")
	}
	if _, err := change(f.env, "none", "free-name"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("no application: %v", err)
	}

	// Too many names. One from before can still be used.
	if _, err := f.db.Exec(ctx, "INSERT INTO subdomains (name, tenant) SELECT 'n-' || i, 'acme' FROM generate_series(1, $1::int) i", maxSubdomains); err != nil {
		t.Fatal(err)
	}
	if _, err := change(f.env, "web", "one-more"); err == nil {
		t.Error("there is no limit")
	}
	if a, err := change(f.env, "web", label); err != nil || a.URL != first {
		t.Errorf("back to the old name: %q, %v", a.URL, err)
	}
}

func TestCustomDomain(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	if err := SetDomain(ctx, f.db, "apps.example.com"); err != nil {
		t.Fatal(err)
	}
	set := func(name, to string) (a Application, err error) {
		t.Helper()
		err = pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error { a, err = SetCustomDomain(ctx, tx, f.env, name, to); return err })
		return a, err
	}
	const own = "host: shop.example.org\n"
	url := f.publish(true).URL
	for range 2 {
		if a, err := set("web", "shop.example.org"); err != nil || a.CustomDomain != "shop.example.org" || a.URL != url {
			t.Fatalf("got %+v, %v", a, err)
		}
	}
	f.wait(f.deploy(image("a")), operation.Succeeded)
	if m := f.fake.Manifest(f.app().box); !strings.Contains(m, own) || !strings.Contains(m, "host: "+strings.TrimPrefix(url, "https://")+"\n") || !strings.Contains(m, "tlsRef: custom-domain\n") {
		t.Errorf("not at both addresses:\n%s", m)
	}

	f.create(f.env, "two")
	if _, err := set("two", "shop.example.org"); !errors.Is(err, store.ErrExists) {
		t.Errorf("in use: %v", err)
	}
	for _, s := range []string{"apps.example.com", "x.apps.example.com", "https://a.com", "a.com/", "A.com", "*.a.com", "localhost", "10.0.0.1", "a.com.", strings.Repeat("a.", 130) + "com"} {
		if _, err := set("two", s); err == nil {
			t.Errorf("%q is accepted", s)
		}
	}
	if _, err := set("two", "myapps.example.com"); err != nil {
		t.Errorf("only looks like the domain of the operator: %v", err)
	}

	// Private has no address at all, and without a domain it is free.
	f.publish(false)
	f.wait(f.deploy(image("a")), operation.Succeeded)
	if m := f.fake.Manifest(f.app().box); strings.Contains(m, "Ingress") {
		t.Errorf("private:\n%s", m)
	}
	if a, err := set("web", ""); err != nil || a.CustomDomain != "" {
		t.Errorf("removed: %+v, %v", a, err)
	}
	if _, err := set("two", "shop.example.org"); err != nil {
		t.Errorf("after the first left it: %v", err)
	}
}

// TestSubdomainSaysTheEnvironment makes the application of staging first.
func TestSubdomainSaysTheEnvironment(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	if err := SetDomain(ctx, f.db, "example.com"); err != nil {
		t.Fatal(err)
	}
	live, staging := f.environment(Environment{"acme", "new", "production"}), f.environment(Environment{"acme", "new", "staging"})
	for _, x := range []struct {
		e    Environment
		want string
	}{{staging, `^https://new-web-staging-[a-z2-7]{5}\.example\.com$`}, {live, `^https://new-web-[a-z2-7]{5}\.example\.com$`}} {
		if a := f.create(x.e, "web"); !regexp.MustCompile(x.want).MatchString(a.URL) {
			t.Errorf("%s: got %q", x.e.Name, a.URL)
		}
	}

	// Too long, so it is cut, and keeps its random part.
	long := strings.Repeat("a", 30)
	if a := f.create(f.environment(Environment{"acme", long, "staging"}), long); !regexp.MustCompile(`^https://a{30}-a{18}-staging-[a-z2-7]{5}\.example\.com$`).MatchString(a.URL) {
		t.Errorf("long: got %q", a.URL)
	}

	// Before, the first one got the short name in any environment. It keeps it.
	old := f.environment(Environment{"acme", "old", "staging"})
	box := f.create(old, "web").box
	if _, err := f.db.Exec(ctx, "INSERT INTO subdomains (name, tenant) VALUES ('old-web', 'acme')"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(ctx, "UPDATE applications SET subdomain = 'old-web' WHERE box = $1", box); err != nil {
		t.Fatal(err)
	}
	const kept = "https://old-web.example.com"
	if a := f.create(f.environment(Environment{"acme", "old", "production"}), "web"); a.URL == kept || !strings.HasPrefix(a.URL, "https://old-web-") {
		t.Errorf("production beside an old one: %q", a.URL)
	}
	f.do(func(tx pgx.Tx) error {
		_, err := Deploy(ctx, tx, old, "web", image("a"))
		return err
	})
	if a, err := Get(ctx, f.db, old, "web"); err != nil || a.URL != kept {
		t.Errorf("an old one moved to %q, %v", a.URL, err)
	}
}

// Of those that pick the same name at once, one gets it, also if it is left from
// an application that was deleted.
func TestSubdomainsAtOnce(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	if _, err := f.db.Exec(ctx, "INSERT INTO subdomains (name, tenant) VALUES ('left-name', 'acme')"); err != nil {
		t.Fatal(err)
	}
	for i := range 8 {
		f.create(f.env, fmt.Sprintf("app-%d", i))
	}
	for _, name := range []string{"new-name", "left-name"} {
		var wg sync.WaitGroup
		errs := make([]error, 8)
		for i := range errs {
			wg.Go(func() {
				errs[i] = pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error {
					_, err := ChangeSubdomain(ctx, tx, f.env, fmt.Sprintf("app-%d", i), name)
					return err
				})
			})
		}
		wg.Wait()
		won := 0
		for _, err := range errs {
			if err == nil {
				won++
			} else if !errors.Is(err, store.ErrExists) {
				t.Errorf("%s: %v", name, err)
			}
		}
		if won != 1 {
			t.Errorf("%s: %d have it", name, won)
		}
	}
}

// The second waits for the first, and then sees that the name is in use.
func TestSubdomainThatIsBeingTaken(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.create(f.env, "one")
	f.create(f.env, "two")
	second := make(chan error, 1)
	f.do(func(tx pgx.Tx) error {
		if _, err := ChangeSubdomain(ctx, tx, f.env, "one", "same-name"); err != nil {
			return err
		}
		go func() {
			second <- pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error { _, err := ChangeSubdomain(ctx, tx, f.env, "two", "same-name"); return err })
		}()
		f.eventually("the second waits", func() bool {
			waits := false
			err := f.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock')").Scan(&waits)
			return err == nil && waits
		})
		return nil
	})
	if err := <-second; !errors.Is(err, store.ErrExists) {
		t.Errorf("got %v", err)
	}
}

func TestStopped(t *testing.T) {
	f := setup(t)
	stop := func(on bool) {
		t.Helper()
		f.do(func(tx pgx.Tx) error {
			a, err := Update(context.Background(), tx, nil, f.env, "web", func(s *Settings) error { s.Stopped = on; return nil })
			if a.Stopped != on || a.Replicas != 1 {
				t.Errorf("stopped %t: %+v", on, a)
			}
			return err
		})
		f.wait(f.deploy(""), operation.Succeeded)
	}
	f.wait(f.deploy(image("a")), operation.Succeeded)
	stop(true)
	f.wait(f.deploy(image("b")), operation.Succeeded) // a push does not start it
	if m := f.fake.Manifest(f.app().box); !strings.Contains(m, "replicas: 0\n") {
		t.Errorf("it runs:\n%s", m)
	}
	stop(false)
	if m := f.fake.Manifest(f.app().box); !strings.Contains(m, "replicas: 1\n") || !strings.Contains(m, image("b")) {
		t.Errorf("it does not go on:\n%s", m)
	}
}
