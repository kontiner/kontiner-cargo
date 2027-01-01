package database

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/url"
	"path"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/savana-id/kontiner-cargo/internal/database/dbtest"
)

func files(m map[string]string) fs.FS {
	out := fstest.MapFS{"README.md": {Data: []byte("not a migration")}}
	for name, sql := range m {
		out[name] = &fstest.MapFile{Data: []byte(sql)}
	}
	return out
}

func connect(t *testing.T, url string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func count(t *testing.T, pool *pgxpool.Pool, sql string) (n int) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), sql).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

var discard = slog.New(slog.DiscardHandler)

const first = "CREATE TABLE a (id int); INSERT INTO a VALUES (1);"

func TestOpenTwice(t *testing.T) {
	url := dbtest.URL(t)
	for range 2 {
		pool, err := Open(context.Background(), url, discard)
		if err != nil {
			t.Fatal(err)
		}
		pool.Close()
	}
}

// At the first install, Kontiner Cargo starts before its PostgreSQL.
func TestOpenWaitsForTheDatabase(t *testing.T) {
	u, err := url.Parse(dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	server := u.Host
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	u.Host = l.Addr().String()
	l.Close() // nothing answers at this address now

	var out bytes.Buffer
	opened := make(chan error, 1)
	go func() {
		pool, err := Open(t.Context(), u.String(), slog.New(slog.NewTextHandler(&out, nil)))
		if err == nil {
			pool.Close()
		}
		opened <- err
	}()
	select {
	case err := <-opened:
		t.Fatalf("did not wait: %v", err)
	case <-time.After(1500 * time.Millisecond):
	}

	if l, err = net.Listen("tcp", u.Host); err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer in.Close()
				to, err := net.Dial("tcp", server)
				if err != nil {
					return
				}
				defer to.Close()
				go io.Copy(to, in)
				io.Copy(in, to)
			}()
		}
	}()
	select {
	case err := <-opened:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("did not connect after the database started")
	}
	if n := strings.Count(out.String(), "waiting for the database"); n != 1 {
		t.Errorf("logged %d times that it waits, want once:\n%s", n, out.String())
	}
}

func TestOpenDoesNotWaitInVain(t *testing.T) {
	u, err := url.Parse(dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	missing := *u
	missing.Path = "/no_such_database"
	if _, err := Open(t.Context(), missing.String(), discard); err == nil {
		t.Error("opened a database that does not exist")
	}

	// Nothing answers, and the program is told to stop.
	u.Host = "127.0.0.1:1"
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := Open(ctx, u.String(), discard); err == nil {
		t.Error("connected to nothing")
	}

	// Nothing answers until the limit.
	pool := connect(t, u.String())
	if err := wait(t.Context(), pool, 0, discard); err == nil {
		t.Error("waited for nothing and returned no error")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("took %s", d)
	}
}

func TestOnlyNewMigrationsRun(t *testing.T) {
	pool := connect(t, dbtest.URL(t))
	ctx := context.Background()
	m := map[string]string{"0001_a.sql": first}
	if err := migrate(ctx, pool, files(m), discard); err != nil {
		t.Fatal(err)
	}
	m["0002_b.sql"] = "INSERT INTO a VALUES (2)"
	if err := migrate(ctx, pool, files(m), discard); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, "SELECT count(*) FROM a"); n != 2 {
		t.Errorf("%d rows, want 2", n)
	}
}

func TestReplicasThatStartTogether(t *testing.T) {
	url := dbtest.URL(t)
	f := files(map[string]string{"0001_a.sql": "SELECT pg_sleep(0.2); " + first})
	pools := make([]*pgxpool.Pool, 5)
	for i := range pools {
		pools[i] = connect(t, url)
	}
	var wg sync.WaitGroup
	for _, pool := range pools {
		wg.Go(func() {
			if err := migrate(context.Background(), pool, f, discard); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := count(t, pools[0], "SELECT count(*) FROM a"); n != 1 {
		t.Errorf("the migration ran %d times", n)
	}
}

func TestFailureChangesNothing(t *testing.T) {
	pool := connect(t, dbtest.URL(t))
	err := migrate(context.Background(), pool, files(map[string]string{
		"0001_a.sql": first,
		"0002_b.sql": "INSERT INTO missing VALUES (1)",
	}), discard)
	if err == nil || !strings.Contains(err.Error(), "0002_b.sql") {
		t.Fatalf("error does not name the migration: %v", err)
	}
	if n := count(t, pool, "SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public'"); n != 0 {
		t.Errorf("%d tables are left", n)
	}
}

func TestChangedMigrationIsRefused(t *testing.T) {
	pool := connect(t, dbtest.URL(t))
	ctx := context.Background()
	if err := migrate(ctx, pool, files(map[string]string{"0001_a.sql": first}), discard); err != nil {
		t.Fatal(err)
	}
	err := migrate(ctx, pool, files(map[string]string{"0001_a.sql": first + " "}), discard)
	if err == nil || !strings.Contains(err.Error(), "0001_a.sql was changed") {
		t.Errorf("got %v", err)
	}
}

func TestOlderVersionStillStarts(t *testing.T) {
	pool := connect(t, dbtest.URL(t))
	ctx := context.Background()
	old := map[string]string{"0001_a.sql": first}
	if err := migrate(ctx, pool, files(map[string]string{"0001_a.sql": first, "0002_b.sql": "SELECT 1"}), discard); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	if err := migrate(ctx, pool, files(old), slog.New(slog.NewTextHandler(&logs, nil))); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "newer version") {
		t.Errorf("no warning: %s", &logs)
	}
}

func TestWrongFileNames(t *testing.T) {
	for _, name := range []string{"1_a.sql", "0001-a.sql", "0002_a.sql"} {
		if _, err := readMigrations(files(map[string]string{name: ""})); err == nil {
			t.Errorf("%s is accepted", name)
		}
	}
}

func TestEmbeddedMigrationsAreValid(t *testing.T) {
	f, err := fs.Sub(embedded, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readMigrations(f); err != nil {
		t.Error(err)
	}
}

func TestErrorDoesNotShowThePassword(t *testing.T) {
	for _, url := range []string{
		"postgres://u:hunter2@127.0.0.1:1/x",
		"postgres://u:hunter2@127.0.0.1:port/x",
		"postgres://u:hunter2@127.0.0.1/x?sslmode=wrong",
	} {
		var out bytes.Buffer
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond) // the first waits for the database
		_, err := Open(ctx, url, slog.New(slog.NewTextHandler(&out, nil)))
		cancel()
		if err == nil {
			t.Errorf("%s: no error", url)
		} else if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("the error shows the password: %v", err)
		}
		if strings.Contains(out.String(), "hunter2") {
			t.Errorf("the log shows the password: %s", out.String())
		}
	}
}

// Applications that had an address keep it, and all others are private.
func TestPublicApplicationsStayPublic(t *testing.T) {
	for _, domain := range []string{"apps.example.com", ""} {
		pool := connect(t, dbtest.URL(t))
		ctx := context.Background()
		names, err := fs.Glob(embedded, "migrations/*.sql")
		if err != nil {
			t.Fatal(err)
		}
		before := map[string]string{}
		for _, name := range names {
			if base := path.Base(name); base < "0021" {
				b, err := fs.ReadFile(embedded, name)
				if err != nil {
					t.Fatal(err)
				}
				before[base] = string(b)
			}
		}
		if err := migrate(ctx, pool, files(before), discard); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO tenant_names (name) VALUES ('acme') ON CONFLICT DO NOTHING;
			INSERT INTO tenants (name) VALUES ('acme');
			INSERT INTO projects (tenant, name) VALUES ('acme', 'shop');
			INSERT INTO environments (tenant, project, name) VALUES ('acme', 'shop', 'production');
			INSERT INTO subdomains (name, tenant) VALUES ('shop-web', 'acme');
			INSERT INTO applications (tenant, project, environment, name, box, port, health_path, replicas, cpu_millis, memory_mib, storage_mib, subdomain)
				SELECT 'acme', 'shop', 'production', name, name, 8080, '/', 1, 500, 512, 1024, subdomain FROM (VALUES ('web', 'shop-web'), ('older', NULL)) x (name, subdomain)`); err != nil {
			t.Fatal(err)
		}
		if domain != "" {
			if _, err := pool.Exec(ctx, "INSERT INTO apps_domain (domain) VALUES ($1)", domain); err != nil {
				t.Fatal(err)
			}
		}
		all, err := fs.Sub(embedded, "migrations")
		if err != nil {
			t.Fatal(err)
		}
		if err := migrate(ctx, pool, all, discard); err != nil {
			t.Fatal(err)
		}
		public, private := count(t, pool, "SELECT count(*) FROM applications WHERE public AND name = 'web'"), count(t, pool, "SELECT count(*) FROM applications WHERE NOT public")
		if want := map[string][2]int{"": {0, 2}, "apps.example.com": {1, 1}}[domain]; [2]int{public, private} != want {
			t.Errorf("domain %q: %d public, %d private, want %v", domain, public, private, want)
		}
	}
}
