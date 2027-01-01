// Package dbtest gives tests an empty PostgreSQL database.
package dbtest

import (
	"context"
	"crypto/rand"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Env names the server that tests use. `make check` starts one and sets it.
const Env = "KONTINER_CARGO_TEST_DATABASE_URL"

// URL creates an empty database and returns its address. The database is
// deleted when the test ends. Without a server the test is skipped, but in CI
// it fails, so that it cannot be skipped there unnoticed.
func URL(t testing.TB) string {
	t.Helper()
	server := os.Getenv(Env)
	if server == "" {
		if os.Getenv("CI") != "" {
			t.Fatal(Env + " is not set")
		}
		t.Skip(Env + " is not set; run `make check`")
	}
	u, err := url.Parse(server)
	if err != nil {
		t.Fatal(err)
	}
	name := "test_" + strings.ToLower(rand.Text())
	run := func(sql string) {
		ctx := context.Background()
		c, err := pgx.Connect(ctx, server)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close(ctx)
		if _, err := c.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	run("CREATE DATABASE " + name)
	t.Cleanup(func() { run("DROP DATABASE " + name + " WITH (FORCE)") })
	u.Path = "/" + name
	return u.String()
}
