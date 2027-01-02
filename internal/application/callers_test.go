package application

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/kontiner/kontiner-cargo/internal/operation"
)

func TestNetworkGroup(t *testing.T) {
	seen := map[string]bool{}
	for _, e := range []Environment{{"acme", "shop", "production"}, {"acme", "shop", "staging"}, {"acme", "shop-production", "a"}, {"acme", "shop", "production-a"}} {
		g := e.networkGroup()
		if !regexp.MustCompile(`^env-[0-9a-f]{16}$`).MatchString(g) || seen[g] {
			t.Errorf("%v: %s", e, g)
		}
		seen[g] = true
	}
}

// The applications and databases of an environment reach each other.
func TestEnvironmentIsANetwork(t *testing.T) {
	f := setup(t)
	a := f.app()
	if want := "http://web." + a.box + ".kontiner.internal:8080"; a.InternalURL != want {
		t.Errorf("got %s, want %s", a.InternalURL, want)
	}
	f.wait(f.deploy(image("a")), operation.Succeeded)
	line := "networkGroup: " + f.env.networkGroup() + "\n"
	if m := f.fake.Manifest(a.box); !strings.Contains(m, line) || strings.Contains(m, "shareWith") {
		t.Errorf("manifest:\n%s", m)
	}
	if d := f.createDatabase("db"); !strings.Contains(f.fake.Manifest(f.waitDatabase("db", operation.Succeeded).box), line) {
		t.Errorf("manifest of the database:\n%s", f.fake.Manifest(d.box))
	}
	staging := f.environment(Environment{"acme", "shop", "staging"})
	f.create(staging, "web")
	var d Deployment
	f.do(func(tx pgx.Tx) (err error) {
		d, err = Deploy(context.Background(), tx, staging, "web", image("a"))
		return err
	})
	f.eventually("the one in staging runs", func() bool {
		box, err := Box(context.Background(), f.db, staging, "web")
		m := f.fake.Manifest(box)
		return err == nil && strings.Contains(m, "networkGroup: "+staging.networkGroup()+"\n") && d.ID != ""
	})
}
