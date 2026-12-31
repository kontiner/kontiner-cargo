package application

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"go.yaml.in/yaml/v3"

	"github.com/savana-id/kontiner/sdk"

	"github.com/savana-id/kontiner-cargo/internal/operation"
	"github.com/savana-id/kontiner-cargo/internal/store"
)

func plain(name, value string) SetVariable {
	return SetVariable{Name: name, Value: &value, Secret: new(false)}
}
func secret(name, value string) SetVariable {
	return SetVariable{Name: name, Value: &value, Secret: new(true)}
}

func (f fixture) set(set ...SetVariable) (d *Deployment) {
	f.Helper()
	f.do(func(tx pgx.Tx) (err error) {
		_, d, err = ChangeVariables(context.Background(), tx, f.fake, f.env, "web", set, nil)
		return err
	})
	return d
}

// gets returns the variables of a container of the manifest that was applied
// last, as Kontiner would make them.
func (f fixture) gets() map[string]string {
	f.Helper()
	box := f.app().box
	got := map[string]string{}
	d := yaml.NewDecoder(strings.NewReader(f.fake.Manifest(box)))
	for {
		var doc struct{ Spec workload }
		if d.Decode(&doc) != nil {
			return got
		}
		for _, v := range doc.Spec.Env {
			got[v.Name] = v.Value
		}
		for _, r := range doc.Spec.SecretEnvFrom {
			values := f.fake.Secret(box, r.Ref)
			if values == nil {
				f.Errorf("Secret %s is missing", r.Ref)
			}
			for k, v := range values {
				got[k] = string(v)
			}
		}
	}
}

func (f fixture) secrets() int {
	f.Helper()
	list, err := f.fake.ListSecrets(context.Background(), f.app().box)
	if err != nil {
		f.Fatal(err)
	}
	return len(list)
}

func TestVariables(t *testing.T) {
	f := setup(t)
	if d := f.set(plain("LEVEL", "info"), secret("KEY", "one")); d != nil {
		t.Errorf("deployed without an image: %+v", d)
	}
	f.wait(f.deploy(image("a")), operation.Succeeded)
	if got := f.gets(); got["LEVEL"] != "info" || got["KEY"] != "one" || got["PORT"] != "8080" {
		t.Errorf("got %v", got)
	}
	d := f.set(secret("KEY", "two"))
	if d == nil || d.Image != image("a") {
		t.Fatalf("got %+v", d)
	}
	f.wait(*d, operation.Succeeded)
	if got := f.gets(); got["LEVEL"] != "info" || got["KEY"] != "two" {
		t.Errorf("got %v", got)
	}
	if n := f.secrets(); n != 1 {
		t.Errorf("%d Secrets: the old value is still there", n)
	}
	if d := f.set(plain("LEVEL", "info")); d != nil {
		t.Errorf("deployed though nothing changed: %+v", d)
	}
}

// Kontiner goes back to the version before, which must find its old values.
func TestOldValuesStayWhenARolloutFails(t *testing.T) {
	f := setup(t)
	f.set(secret("KEY", "good"))
	f.wait(f.deploy(image("a")), operation.Succeeded)
	before := f.fake.Manifest(f.app().box)
	f.fake.Hold()
	d := *f.set(secret("KEY", "bad"))
	f.fake.Finish(f.kontinerOperation(d), sdk.PhaseFailed, "not ready")
	f.wait(d, operation.Failed)
	list, err := f.fake.ListSecrets(context.Background(), f.app().box)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range list {
		if strings.Contains(before, s.Name) {
			found = string(f.fake.Secret(f.app().box, s.Name)["KEY"]) == "good"
		}
	}
	if !found {
		t.Error("the old value is gone")
	}
}

// Deployments that wait still need the values of when they were made.
func TestWaitingDeploymentsKeepTheirValues(t *testing.T) {
	f := setup(t)
	f.set(secret("KEY", "one"))
	f.fake.Hold()
	first := f.deploy(image("a"))
	op := f.kontinerOperation(first)
	second := *f.set(secret("KEY", "two"))
	third := *f.set(secret("KEY", "three"))
	for i, d := range []Deployment{first, second, third} {
		op = f.kontinerOperation(d)
		if got, want := f.gets()["KEY"], []string{"one", "two", "three"}[i]; got != want {
			t.Errorf("deployment %d: got %q, want %q", i, got, want)
		}
		f.fake.Finish(op, sdk.PhaseSucceeded, "")
		f.wait(d, operation.Succeeded)
	}
	if n := f.secrets(); n != 1 {
		t.Errorf("%d Secrets are left", n)
	}
}

func TestSecretsOfAFailedRequestAreDeleted(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	stop := errors.New("stop")
	err := pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error {
		_, _, err := ChangeVariables(ctx, tx, f.fake, f.env, "web", []SetVariable{secret("KEY", "x")}, nil)
		return errors.Join(err, stop)
	})
	if !errors.Is(err, stop) || f.secrets() != 1 {
		t.Fatalf("%v, %d Secrets", err, f.secrets())
	}
	f.wait(f.deploy(image("a")), operation.Succeeded)
	if n := f.secrets(); n != 0 {
		t.Errorf("%d Secrets are left", n)
	}
}

func TestDeleteAlsoDeletesSecrets(t *testing.T) {
	for _, deployed := range []bool{true, false} {
		t.Run(map[bool]string{true: "deployed", false: "never deployed"}[deployed], func(t *testing.T) {
			f := setup(t)
			ctx := context.Background()
			f.set(secret("KEY", "x"), plain("LEVEL", "info"))
			if deployed {
				f.wait(f.deploy(image("a")), operation.Succeeded)
			}
			box := f.app().box
			f.do(func(tx pgx.Tx) error { _, err := Delete(ctx, tx, f.env, "web"); return err })
			f.eventually("the application is gone", func() bool {
				_, err := Get(ctx, f.db, f.env, "web")
				return errors.Is(err, store.ErrNotFound)
			})
			if list, _ := f.fake.ListSecrets(ctx, box); len(list) != 0 {
				t.Errorf("left: %+v", list)
			}
		})
	}
}

func TestDeleteAgainAfterItFailed(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.fake.Fail(&sdk.TransportError{Err: errors.New("no route")})
	f.do(func(tx pgx.Tx) error { _, err := Delete(ctx, tx, f.env, "web"); return err })
	// As the worker does when it gives up after an hour.
	f.eventually("the delete gave up", func() bool {
		tag, err := f.db.Exec(ctx, "UPDATE operations SET state = 'failed', finished_at = now(), lease = NULL, leased_until = NULL WHERE failures > 0 AND leased_until IS NULL")
		return err == nil && tag.RowsAffected() == 1
	})
	f.fake.Fail(nil)
	f.do(func(tx pgx.Tx) error { _, err := Delete(ctx, tx, f.env, "web"); return err })
	f.eventually("the application is gone", func() bool {
		_, err := Get(ctx, f.db, f.env, "web")
		return errors.Is(err, store.ErrNotFound)
	})
}

func TestValuesReachTheContainerUnchanged(t *testing.T) {
	f := setup(t)
	want := map[string]string{}
	var set []SetVariable
	for i, v := range []string{"", "yes", "null", "0123", "1e3", "~", " a ", "a: b", "- a", "# a", "a #b", "'\"\\", "$HOME ${X} {{x}}", "a\nb\n", "\n", "\ta",
		"a\r\nb", "\x01\x7f", "\u2028", "\ufeffa", "é😀", "---\nkind: Box", "&a", "*a", "!!int 3", "%a", "|", ">"} {
		name := "V" + string(rune('A'+i/26)) + string(rune('A'+i%26))
		want[name] = v
		set = append(set, plain(name, v))
	}
	f.set(set...)
	f.wait(f.deploy(image("a")), operation.Succeeded)
	got := f.gets()
	for name, v := range want {
		if got[name] != v {
			t.Errorf("got %q, want %q", got[name], v)
		}
	}
}

func TestWrongVariables(t *testing.T) {
	many := func(n int, make func(string, string) SetVariable, value string) (l []SetVariable) {
		for i := range n {
			l = append(l, make("V"+strings.Repeat("x", i), value))
		}
		return l
	}
	now := map[string]Variable{"OLD": {Name: "OLD", Value: new("x"), size: 1}, "S": {Name: "S", Secret: true, ref: "var-a"}}
	for what, c := range map[string]struct {
		set    []SetVariable
		remove []string
		want   string
	}{
		"name":          {[]SetVariable{plain("hunter2 ", "x")}, nil, "set[0]"},
		"digit":         {[]SetVariable{plain("1A", "x")}, nil, "set[0]"},
		"PORT":          {[]SetVariable{plain("PORT", "x")}, nil, "PORT"},
		"zero":          {[]SetVariable{plain("A", "hunter2\x00")}, nil, "zero byte"},
		"no value":      {[]SetVariable{{Name: "OLD"}}, nil, "no value"},
		"no kind":       {[]SetVariable{{Name: "A", Value: new("hunter2")}}, nil, "say with secret"},
		"twice":         {[]SetVariable{plain("A", "hunter2"), plain("A", "x")}, nil, "twice"},
		"and removed":   {[]SetVariable{plain("OLD", "hunter2")}, []string{"OLD"}, "twice"},
		"missing":       {nil, []string{"A"}, "no such variable"},
		"too many":      {many(101, plain, "x"), nil, "100 variables"},
		"many secrets":  {many(50, secret, "x"), nil, "50 secret"},
		"too long":      {[]SetVariable{secret("A", strings.Repeat("hunter2", 9000))}, nil, "bytes"},
		"long together": {many(20, plain, strings.Repeat("x", 4000)), nil, "bytes"},
	} {
		_, _, err := checkChange(now, c.set, c.remove)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", what, err, c.want)
		} else if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: shows a value: %v", what, err)
		}
	}
	changed, _, err := checkChange(now, []SetVariable{{Name: "S", Value: new("y")}, {Name: "OLD", Value: new("x")}}, nil)
	if err != nil || !slices.ContainsFunc(changed, func(v SetVariable) bool { return v.Name == "S" && *v.Secret }) || len(changed) != 1 {
		t.Errorf("got %+v, %v", changed, err)
	}
}

func TestKontinerIsAwayWhenASecretIsSet(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.fake.Fail(&sdk.APIError{Status: http.StatusBadGateway, Message: "away"})
	err := pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error {
		_, _, err := ChangeVariables(ctx, tx, f.fake, f.env, "web", []SetVariable{secret("KEY", "x")}, nil)
		return err
	})
	if list, lerr := Variables(ctx, f.db, f.env, "web"); err == nil || lerr != nil || len(list) != 0 {
		t.Errorf("%v, %v, %+v", err, lerr, list)
	}
}

func forBuild(name, value string) SetVariable {
	return SetVariable{Name: name, Value: &value, Secret: new(false), Build: new(true)}
}

func (f fixture) buildGets(want ...BuildVariable) {
	f.Helper()
	got, err := BuildVariables(context.Background(), f.db, f.app().box)
	if err != nil || !slices.Equal(got, want) {
		f.Errorf("the build gets %v, %v, want %v", got, err, want)
	}
}

func TestVariablesForTheBuild(t *testing.T) {
	f := setup(t)
	f.set(plain("LEVEL", "info"), secret("KEY", "one"), forBuild("API", "https://a.example.com"))
	f.buildGets(BuildVariable{"API", "https://a.example.com"})
	f.wait(f.deploy(image("a")), operation.Succeeded)
	if got := f.gets(); got["API"] != "https://a.example.com" { // the application gets it too
		t.Errorf("got %v", got)
	}

	// Nothing changes for the application that runs.
	if d := f.set(SetVariable{Name: "LEVEL", Value: new("info"), Build: new(true)}); d != nil {
		t.Errorf("deployed: %+v", d)
	}
	f.buildGets(BuildVariable{"API", "https://a.example.com"}, BuildVariable{"LEVEL", "info"})
	// A new value alone keeps the mark.
	d := f.set(SetVariable{Name: "API", Value: new("https://b.example.com")}, SetVariable{Name: "LEVEL", Value: new("info"), Build: new(false)})
	if d == nil {
		t.Fatal("not deployed")
	}
	f.wait(*d, operation.Succeeded)
	f.buildGets(BuildVariable{"API", "https://b.example.com"})

	for name, v := range map[string]SetVariable{
		"a new secret":               {Name: "NEW", Value: new("hunter2"), Secret: new(true), Build: new(true)},
		"an old secret":              {Name: "KEY", Value: new("hunter2"), Build: new(true)},
		"becomes a secret":           {Name: "API", Value: new("hunter2"), Secret: new(true)},
		"changes how BuildKit works": {Name: "BUILDKIT_SYNTAX", Value: new("hunter2"), Secret: new(false), Build: new(true)},
	} {
		err := pgx.BeginFunc(context.Background(), f.db, func(tx pgx.Tx) error {
			_, _, err := ChangeVariables(context.Background(), tx, f.fake, f.env, "web", []SetVariable{v}, nil)
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "cannot be for the build") || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: got %v", name, err)
		}
	}
	f.buildGets(BuildVariable{"API", "https://b.example.com"})
	f.set(SetVariable{Name: "API", Value: new("hunter2"), Secret: new(true), Build: new(false)})
	f.buildGets()
	// Only to remove one is a change for the application too.
	f.do(func(tx pgx.Tx) error {
		_, d, err := ChangeVariables(context.Background(), tx, f.fake, f.env, "web", nil, []string{"API"})
		if d == nil {
			t.Error("not deployed")
		}
		return err
	})
}
