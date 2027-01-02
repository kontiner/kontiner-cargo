package application

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner/sdk"

	"github.com/kontiner/kontiner-cargo/internal/input"
	"github.com/kontiner/kontiner-cargo/internal/operation"
	"github.com/kontiner/kontiner-cargo/internal/seal"
	"github.com/kontiner/kontiner-cargo/internal/store"
)

var testKey = func() *seal.Key {
	k, err := seal.New("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		panic(err)
	}
	return k
}()

// postgresNames are the variables of a database, as names shows them.
const postgresNames = "DATABASE_URL POSTGRES_DB POSTGRES_HOST POSTGRES_PASSWORD POSTGRES_PORT POSTGRES_URL POSTGRES_USER "

func (f fixture) tryDatabase(name, application, variable string) error {
	return pgx.BeginFunc(context.Background(), f.db, func(tx pgx.Tx) error {
		_, err := CreateDatabase(context.Background(), tx, f.all, testKey, f.env, name, DefaultTemplate, application, variable, DatabaseDefaults)
		return err
	})
}

func (f fixture) createDatabase(name string) Database {
	f.Helper()
	if err := f.tryDatabase(name, "web", DefaultVariable); err != nil {
		f.Fatal(err)
	}
	return f.database(name)
}

func (f fixture) database(name string) Database {
	f.Helper()
	d, err := GetDatabase(context.Background(), f.db, f.env, name)
	if err != nil {
		f.Fatal(err)
	}
	return d
}

func (f fixture) waitDatabase(name string, state operation.State) Database {
	f.Helper()
	f.eventually("database is "+string(state), func() bool { return f.database(name).State == state })
	return f.database(name)
}

// last waits until the last deployment of the application ends.
func (f fixture) last(state operation.State) Deployment {
	f.Helper()
	list, err := Deployments(context.Background(), f.db, f.env, "web", "", 1)
	if err != nil || len(list) != 1 {
		f.Fatalf("%+v, %v", list, err)
	}
	return f.wait(list[0], state)
}

func (f fixture) names() (names string) {
	f.Helper()
	list, err := Variables(context.Background(), f.db, f.env, "web")
	if err != nil {
		f.Fatal(err)
	}
	for _, v := range list {
		names += v.Name + " "
	}
	return names
}

func (f fixture) deleteDatabase(name string) error {
	return pgx.BeginFunc(context.Background(), f.db, func(tx pgx.Tx) error {
		_, err := DeleteDatabase(context.Background(), tx, f.env, name)
		return err
	})
}

func (f fixture) gone(name string) {
	f.Helper()
	f.eventually("the database is gone", func() bool {
		_, err := GetDatabase(context.Background(), f.db, f.env, name)
		return errors.Is(err, store.ErrNotFound)
	})
}

func TestDatabase(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.wait(f.deploy(image("a")), operation.Succeeded)
	f.fake.Hold()
	d := f.createDatabase("main")
	var op string
	f.eventually("Kontiner makes the database", func() bool {
		return f.db.QueryRow(ctx, "SELECT progress->>'operation' FROM operations WHERE id = $1 AND progress IS NOT NULL", d.Operation).Scan(&op) == nil
	})

	// While it is made, the application does not get the variable, and a
	// deployment does not delete its Secret as unused.
	if got := f.names(); got != "" {
		t.Errorf("variables: %s", got)
	}
	other := f.deploy(image("b"))
	f.fake.Finish(f.kontinerOperation(other), sdk.PhaseSucceeded, "")
	f.wait(other, operation.Succeeded)
	if got := f.gets(); got[DefaultVariable] != "" || f.secrets() != 1 {
		t.Errorf("got %v and %d Secrets", got, f.secrets())
	}
	if err := f.tryDatabase("second", "web", DefaultVariable); !errors.As(err, new(input.Error)) {
		t.Errorf("the variable is taken: %v", err)
	}

	f.fake.Finish(op, sdk.PhaseSucceeded, "")
	if d = f.waitDatabase("main", operation.Succeeded); !d.Connected || f.names() != postgresNames {
		t.Errorf("%+v, %s", d, f.names())
	}
	list, _ := Deployments(ctx, f.db, f.env, "web", "", 1)
	f.fake.Finish(f.kontinerOperation(list[0]), sdk.PhaseSucceeded, "")
	if now := f.last(operation.Succeeded); now.ID == other.ID || now.Image != image("b") {
		t.Errorf("not deployed again: %+v", now)
	}
	u, err := url.Parse(f.gets()[DefaultVariable])
	if err != nil {
		t.Fatal(err)
	}
	password, _ := u.User.Password()
	if u.Host != "postgres."+d.box+".kontiner.internal:5432" || u.User.Username() != "app" || u.Path != "/app" ||
		len(password) < 26 || string(f.fake.Secret(d.box, credentials)["password"]) != password {
		t.Errorf("got %s", u.Redacted())
	}
	if m := f.fake.Manifest(d.box); !strings.Contains(m, "shareWith:\n    - "+f.app().box+"\n") || strings.Contains(m, password) {
		t.Errorf("manifest:\n%s", m)
	}
}

func TestDatabaseVariableIsNotForUsers(t *testing.T) {
	f := setup(t)
	f.createDatabase("main")
	f.waitDatabase("main", operation.Succeeded)
	for what, c := range map[string]struct {
		set    []SetVariable
		remove []string
	}{"set": {[]SetVariable{plain(DefaultVariable, "x")}, nil}, "remove": {nil, []string{DefaultVariable}}} {
		err := pgx.BeginFunc(context.Background(), f.db, func(tx pgx.Tx) error {
			_, _, err := ChangeVariables(context.Background(), tx, f.all, f.env, "web", c.set, c.remove)
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "belongs to the database main") {
			t.Errorf("%s: %v", what, err)
		}
	}
	f.set(plain("LEVEL", "info"))
	if got := f.names(); got != "DATABASE_URL LEVEL "+strings.TrimPrefix(postgresNames, "DATABASE_URL ") {
		t.Errorf("variables: %s", got)
	}
	f.set(plain("PGHOST", "x"))
	if err := f.tryDatabase("second", "web", "PGHOST"); !errors.As(err, new(input.Error)) {
		t.Errorf("a variable of the user: %v", err)
	}
	if err := f.tryDatabase("second", "web", "SECOND_URL"); err != nil {
		t.Error(err)
	}
}

func TestWrongDatabases(t *testing.T) {
	f := setup(t)
	for _, c := range [][3]string{{"Main", "web", "X"}, {"main", "missing", "X"}, {"main", "", "X"}, {"main", "web", "1X"}, {"main", "web", "PORT"}} {
		if err := f.tryDatabase(c[0], c[1], c[2]); !errors.As(err, new(input.Error)) || strings.Contains(err.Error(), "postgresql:") {
			t.Errorf("%v: got %v", c, err)
		}
	}
	f.createDatabase("main")
	if err := f.tryDatabase("main", "web", "X"); !errors.Is(err, store.ErrExists) {
		t.Errorf("twice: %v", err)
	}
	f.env.Name = "missing"
	if err := f.tryDatabase("main", "web", "X"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("no environment: %v", err)
	}
}

func TestUpdateDatabase(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.createDatabase("main")
	f.waitDatabase("main", operation.Succeeded)
	update := func(change func(*DatabaseSettings)) error {
		return pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error {
			_, err := UpdateDatabase(ctx, tx, f.all, f.env, "main", func(s *DatabaseSettings) error { change(s); return nil })
			return err
		})
	}
	if err := update(func(s *DatabaseSettings) { s.StorageGiB, s.MemoryMiB = 20, 1024 }); err != nil {
		t.Fatal(err)
	}
	d := f.waitDatabase("main", operation.Succeeded)
	if m := f.fake.Manifest(d.box); d.StorageGiB != 20 || !strings.Contains(m, "size: 20Gi") || !strings.Contains(m, "shared_buffers=256MB") {
		t.Errorf("%+v\n%s", d, m)
	}
	for _, change := range []func(*DatabaseSettings){func(s *DatabaseSettings) { s.StorageGiB = 19 }, func(s *DatabaseSettings) { s.MemoryMiB = 1 }} {
		if err := update(change); !errors.As(err, new(input.Error)) {
			t.Errorf("got %v", err)
		}
	}
	if n, _ := Deployments(ctx, f.db, f.env, "web", "", 10); len(n) != 0 {
		t.Errorf("deployed an application without an image: %+v", n)
	}
}

func TestDatabaseThatFails(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.fake.Hold()
	d := f.createDatabase("main")
	finish := func(phase, reason string) {
		t.Helper()
		var op string
		f.eventually("Kontiner has it", func() bool {
			return f.db.QueryRow(ctx, "SELECT progress->>'operation' FROM operations WHERE id = $1 AND progress IS NOT NULL", f.database("main").Operation).Scan(&op) == nil
		})
		f.fake.Finish(op, phase, reason)
	}
	finish(sdk.PhaseFailed, "no node has room")
	if d = f.waitDatabase("main", operation.Failed); d.Connected || d.Reason != "The rollout failed: no node has room" || f.names() != "" {
		t.Errorf("got %+v, %s", d, f.names())
	}
	f.do(func(tx pgx.Tx) error { // again
		_, err := UpdateDatabase(ctx, tx, f.all, f.env, "main", func(*DatabaseSettings) error { return nil })
		return err
	})
	finish(sdk.PhaseSucceeded, "")
	if d = f.waitDatabase("main", operation.Succeeded); !d.Connected {
		t.Errorf("got %+v", d)
	}
}

func TestDeleteDatabase(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.wait(f.deploy(image("a")), operation.Succeeded)
	d := f.createDatabase("main")
	f.waitDatabase("main", operation.Succeeded)
	f.last(operation.Succeeded)
	if f.gets()[DefaultVariable] == "" {
		t.Fatal("not connected")
	}
	deleteApp := func() error {
		return pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error { _, err := Delete(ctx, tx, f.env, "web"); return err })
	}
	if err := deleteApp(); !errors.Is(err, store.ErrNotEmpty) {
		t.Errorf("deleted an application with a database: %v", err)
	}
	if err := f.deleteDatabase("main"); err != nil {
		t.Fatal(err)
	}
	f.gone("main")
	f.last(operation.Succeeded)
	if got := f.gets(); got[DefaultVariable] != "" || f.names() != "" || f.secrets() != 0 {
		t.Errorf("got %v, %s, %d Secrets", got, f.names(), f.secrets())
	}
	if list, _ := f.fake.ListSecrets(ctx, d.box); len(list) != 0 || len(f.fake.Boxes()) != 1 {
		t.Errorf("left: %+v, %v", list, f.fake.Boxes())
	}
	var left string
	if err := f.db.QueryRow(ctx, "SELECT volume FROM left_volumes WHERE tenant = 'acme' AND database = 'main'").Scan(&left); err != nil || left != d.box {
		t.Errorf("the volume is not remembered: %q, %v", left, err)
	}
	if err := deleteApp(); err != nil {
		t.Error(err)
	}
}

// Deleting a database that is still being made must not connect it.
func TestDeleteDatabaseThatIsMade(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.wait(f.deploy(image("a")), operation.Succeeded)
	f.fake.Hold()
	d := f.createDatabase("main")
	progress := func(id string) (op string) {
		t.Helper()
		f.eventually("Kontiner has it", func() bool {
			return f.db.QueryRow(ctx, "SELECT progress->>'operation' FROM operations WHERE id = $1 AND progress IS NOT NULL", id).Scan(&op) == nil
		})
		return op
	}
	made := progress(d.Operation)
	if err := f.deleteDatabase("main"); err != nil {
		t.Fatal(err)
	}
	if err := f.deleteDatabase("main"); !errors.Is(err, ErrDeleting) {
		t.Errorf("again: %v", err)
	}
	f.fake.Finish(made, sdk.PhaseSucceeded, "")
	f.fake.Finish(progress(f.database("main").Operation), sdk.PhaseSucceeded, "")
	f.gone("main")
	if list, err := Deployments(ctx, f.db, f.env, "web", "", 10); err != nil || len(list) != 1 {
		t.Errorf("deployed again for nothing: %+v, %v", list, err)
	}
	if got := f.gets(); got[DefaultVariable] != "" {
		t.Errorf("got %v", got)
	}
	if err := f.tryDatabase("main", "web", DefaultVariable); err != nil {
		t.Errorf("the name and variable are not free: %v", err)
	}
}

func TestCredentials(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.wait(f.deploy(image("a")), operation.Succeeded)
	f.createDatabase("main")
	f.waitDatabase("main", operation.Succeeded)
	f.last(operation.Succeeded)
	got := f.gets()
	list, err := Credentials(ctx, f.db, testKey, f.env, "main")
	if err != nil || len(list) != 7 || list[0].Name != DefaultVariable {
		t.Fatalf("%+v, %v", list, err)
	}
	for _, c := range list { // what is shown is what the application has
		if c.Value == nil || *c.Value == "" || got[c.Name] != *c.Value || c.Secret != strings.Contains(*c.Value, got["POSTGRES_PASSWORD"]) {
			t.Errorf("%s: %+v, the application has another", c.Name, c)
		}
	}
	if got["POSTGRES_HOST"] == "" || got["POSTGRES_PORT"] != "5432" || got["POSTGRES_USER"] != "app" || got["POSTGRES_DB"] != "app" {
		t.Errorf("got %v", got)
	}

	// A second one gets its own name, and does not mix with the first.
	if err := f.tryDatabase("more-data", "web", ""); err != nil {
		t.Fatal(err)
	}
	if d := f.waitDatabase("more-data", operation.Succeeded); d.Variable != "MORE_DATA_URL" || len(d.Variables) != 1 {
		t.Errorf("%+v", d)
	}
	f.last(operation.Succeeded)
	if now := f.gets(); now["POSTGRES_PASSWORD"] != got["POSTGRES_PASSWORD"] || now["MORE_DATA_URL"] == "" {
		t.Error("the variables of the first one changed")
	}

	// Without the key nothing secret is shown, and with a wrong one it fails.
	list, err = Credentials(ctx, f.db, nil, f.env, "main")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		if (c.Value == nil) != c.Secret {
			t.Errorf("without a key: %+v", c)
		}
	}
	other, _ := seal.New("YWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWE=")
	if _, err := Credentials(ctx, f.db, other, f.env, "main"); !errors.Is(err, seal.ErrOpen) {
		t.Errorf("with another key: %v", err)
	}
}
