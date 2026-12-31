package application

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner-cargo/internal/operation"
	"github.com/savana-id/kontiner-cargo/internal/tenant"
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
	for _, x := range [][4]string{
		{"shop", "web", "", "shop-web"},
		{"shop", "web", "abc234", "shop-web-abc234"},
		{"xn--bcher-kva", "web", "", "xn-bcher-kva-web"},
		{"a---b", "c", "", "a-b-c"},
		{long, long, "", long + "-" + long},
		{long, long, "abc234", long + "-" + long[:25] + "-abc234"},
		{long, strings.Repeat("a", 24) + "-b", "abc234", long + "-" + long[:24] + "-abc234"},
	} {
		if got := subdomain(x[0], x[1], x[2]); got != x[3] || len(got) > 63 {
			t.Errorf("%q: got %q", x, got)
		}
	}
}

func (f fixture) create(e Environment, name string) (a Application) {
	f.Helper()
	f.do(func(tx pgx.Tx) (err error) {
		a, err = Create(context.Background(), tx, nil, e, name, Defaults)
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
	if a := f.app(); a.URL != "" {
		t.Errorf("without a domain: %s", a.URL)
	}
	host("")
	domain("apps.example.com")
	if a := f.app(); a.URL != "https://shop-web.apps.example.com" {
		t.Errorf("got %q", a.URL)
	}
	host("shop-web.apps.example.com")
	domain("other.example.com") // from the next deployment on
	host("shop-web.other.example.com")
	domain("")
	host("")
	domain("apps.example.com")

	// Each of these would have the same name.
	random := regexp.MustCompile(`^https://shop-web-[a-z2-7]{6}\.apps\.example\.com$`)
	if a := f.create(f.environment(Environment{"acme", "shop", "staging"}), "web"); !random.MatchString(a.URL) {
		t.Errorf("another environment: %q", a.URL)
	}
	if _, err := tenant.Create(ctx, f.db, "other", ""); err != nil {
		t.Fatal(err)
	}
	other := f.environment(Environment{"other", "shop", "production"})
	if a := f.create(other, "web"); !random.MatchString(a.URL) {
		t.Errorf("another tenant: %q", a.URL)
	}

	// One that was made by the version before.
	if _, err := f.db.Exec(ctx, "UPDATE applications SET subdomain = NULL WHERE box = $1", f.app().box); err != nil {
		t.Fatal(err)
	}
	if a := f.app(); a.URL != "" {
		t.Errorf("got %q", a.URL)
	}
	host("shop-web.apps.example.com")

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
	if a := f.create(f.env, "web"); a.URL != "https://shop-web.apps.example.com" {
		t.Errorf("made again: %q", a.URL)
	}
}

func TestSubdomainsAtOnce(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	if err := SetDomain(ctx, f.db, "apps.example.com"); err != nil {
		t.Fatal(err)
	}
	// One name is new, and one is left from an application that was deleted.
	if _, err := f.db.Exec(ctx, "INSERT INTO subdomains (name, tenant) VALUES ('left-web', 'acme')"); err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"new", "left"} {
		var wg sync.WaitGroup
		errs := make([]error, 8)
		for i := range errs {
			e := f.environment(Environment{"acme", project, "env-" + string(rune('a'+i))})
			wg.Go(func() {
				errs[i] = pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error { _, err := Create(ctx, tx, nil, e, "web", Defaults); return err })
			})
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Errorf("%s: %v", project, err)
			}
		}
		n, plain := 0, 0
		if err := f.db.QueryRow(ctx, "SELECT count(DISTINCT subdomain), count(*) FILTER (WHERE subdomain = project || '-web') FROM applications WHERE project = $1", project).Scan(&n, &plain); err != nil || n != 8 || plain != 1 {
			t.Errorf("%s: got %d names, %d without a random part, %v", project, n, plain, err)
		}
	}
}

// The second waits for the first, and then sees that the name is in use.
func TestSubdomainThatIsBeingTaken(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	if _, err := f.db.Exec(ctx, "INSERT INTO subdomains (name, tenant) VALUES ('left-web', 'acme')"); err != nil {
		t.Fatal(err)
	}
	one, two := f.environment(Environment{"acme", "left", "one"}), f.environment(Environment{"acme", "left", "two"})
	second := make(chan error, 1)
	f.do(func(tx pgx.Tx) error {
		if _, err := Create(ctx, tx, nil, one, "web", Defaults); err != nil {
			return err
		}
		go func() {
			second <- pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error { _, err := Create(ctx, tx, nil, two, "web", Defaults); return err })
		}()
		f.eventually("the second waits", func() bool {
			waits := false
			err := f.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock')").Scan(&waits)
			return err == nil && waits
		})
		return nil
	})
	if err := <-second; err != nil {
		t.Error(err)
	}
}
