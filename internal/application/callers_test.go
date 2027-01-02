package application

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/kontiner/kontiner-cargo/internal/operation"
)

func TestCallers(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	add := func(e Environment, name string) (a Application) {
		t.Helper()
		f.do(func(tx pgx.Tx) (err error) {
			a, err = Create(ctx, tx, nil, e, name, Defaults, Install{})
			return err
		})
		return a
	}
	change := func(body string) (a Application, err error) {
		err = pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) (err error) {
			a, err = Update(ctx, tx, nil, f.env, "web", func(s *Settings) error { return json.Unmarshal([]byte(body), s) })
			return err
		})
		return a, err
	}
	// runs deploys, and returns the Boxes that the cluster lets in.
	runs := func() (boxes []string) {
		t.Helper()
		f.wait(f.deploy(image("a")), operation.Succeeded)
		_, list, shared := strings.Cut(f.fake.Manifest(f.app().box), "shareWith:\n")
		for _, line := range strings.Split(list, "\n") {
			box, ok := strings.CutPrefix(line, "    - ")
			if !shared || !ok {
				break
			}
			boxes = append(boxes, box)
		}
		return boxes
	}
	one, two := add(f.env, "one"), add(f.env, "two")
	staging := f.environment(Environment{"acme", "shop", "staging"})
	add(staging, "far")
	if got := runs(); got != nil {
		t.Errorf("nobody was named: %v", got)
	}

	if a, err := change(`{"callers":["two","one"]}`); err != nil || !slices.Equal(a.Callers, []string{"one", "two"}) {
		t.Fatalf("got %v, %v", a.Callers, err)
	}
	if got := runs(); !slices.Equal(got, []string{one.box, two.box}) {
		t.Errorf("got %v", got)
	}
	// As many as before, so that the old list must not be overwritten.
	add(f.env, "zed")
	if a, err := change(`{"callers":["one","zed"]}`); err != nil || !slices.Equal(a.Callers, []string{"one", "zed"}) {
		t.Errorf("got %v, %v", a.Callers, err)
	}
	if a, err := change(`{"callers":["one","two"]}`); err != nil || !slices.Equal(a.Callers, []string{"one", "two"}) {
		t.Errorf("got %v, %v", a.Callers, err)
	}

	// One of another environment has a name that is not in this one.
	if _, err := change(`{"callers":["one","far"]}`); err == nil || !strings.HasSuffix(err.Error(), "no application far") {
		t.Errorf("another environment: %v", err)
	}
	if a := f.app(); !slices.Equal(a.Callers, []string{"one", "two"}) {
		t.Errorf("a wrong change was kept: %v", a.Callers)
	}

	// One that is being deleted does not count, and does not block a change.
	f.do(func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "UPDATE applications SET deleting = true WHERE box = $1", one.box)
		return err
	})
	if a, err := change(`{"port":3000}`); err != nil || !slices.Equal(a.Callers, []string{"two"}) {
		t.Errorf("got %v, %v", a.Callers, err)
	}
	if _, err := change(`{"callers":["one","two"]}`); err == nil {
		t.Error("one that is being deleted can be named")
	}
	// A new one with the same name is somebody else.
	f.do(func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "DELETE FROM applications WHERE box = $1", one.box)
		return err
	})
	add(f.env, "one")
	if got := runs(); !slices.Equal(got, []string{two.box}) {
		t.Errorf("got %v", got)
	}
}
