package application

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner/sdk"

	"github.com/savana-id/kontiner-cargo/internal/operation"
	"github.com/savana-id/kontiner-cargo/internal/store"
)

// targets returns the images to roll back to, as the letter of image.
func (f fixture) targets() (images string) {
	f.Helper()
	list, err := RollbackTargets(context.Background(), f.db, f.env, "web")
	if err != nil {
		f.Fatal(err)
	}
	for _, d := range list {
		images += d.Image[len(d.Image)-1:]
	}
	return images
}

func (f fixture) rollback(to string) (d Deployment, err error) {
	f.Helper()
	err = pgx.BeginFunc(context.Background(), f.db, func(tx pgx.Tx) (err error) {
		d, err = Rollback(context.Background(), tx, f.env, "web", to)
		return err
	})
	return d, err
}

func (f fixture) wantTargets(want string) {
	f.Helper()
	if got := f.targets(); got != want {
		f.Errorf("targets: got %q, want %q", got, want)
	}
}

func TestRollback(t *testing.T) {
	f := setup(t)
	f.wantTargets("")
	f.set(secret("KEY", "old"))
	a := f.deploy(image("a"))
	f.wait(a, operation.Succeeded)
	f.wantTargets("")
	f.wait(*f.set(secret("KEY", "new"), plain("LEVEL", "info")), operation.Succeeded)
	b := f.deploy(image("b"))
	f.wait(b, operation.Succeeded)
	f.wantTargets("a")

	if _, err := f.rollback(b.ID); !errors.Is(err, ErrCannotRollBack) {
		t.Errorf("to what runs: %v", err)
	}
	if _, err := f.rollback("dep_missing"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("to nothing: %v", err)
	}
	if !f.app().AutomaticDeploys {
		t.Error("a rollback that was refused stopped automatic deploys")
	}

	// a is not the last deployment of its image.
	d, err := f.rollback(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d = f.wait(d, operation.Succeeded); d.RollbackTo != a.ID || d.Image != a.Image {
		t.Errorf("got %+v", d)
	}
	if got := f.gets(); got["KEY"] != "new" || got["LEVEL"] != "info" || !strings.Contains(f.fake.Manifest(f.app().box), image("a")) {
		t.Errorf("not the variables of today: %v", got)
	}
	if now := f.app(); now.AutomaticDeploys || now.Current.ID != d.ID {
		t.Errorf("got %+v", now)
	}
	f.wantTargets("b") // and forward again
	f.do(func(tx pgx.Tx) error {
		_, err := SetAutomaticDeploys(context.Background(), tx, f.env, "web", true)
		return err
	})
	if !f.app().AutomaticDeploys {
		t.Error("not on again")
	}
}

func TestRollbackHasTheLastFiveImages(t *testing.T) {
	f := setup(t)
	first := f.deploy(image("0"))
	f.wait(first, operation.Succeeded)
	for _, c := range "123456" {
		f.wait(f.deploy(image(string(c))), operation.Succeeded)
	}
	for _, level := range []string{"a", "b", "c", "d", "e", "f"} { // no new images
		f.wait(*f.set(plain("LEVEL", level)), operation.Succeeded)
	}
	f.wantTargets("54321")
	if _, err := f.rollback(first.ID); !errors.Is(err, ErrCannotRollBack) {
		t.Errorf("to the oldest: %v", err)
	}
}

func TestRollbackOfADeploymentThatDidNotWork(t *testing.T) {
	f := setup(t)
	good := f.deploy(image("a"))
	f.wait(good, operation.Succeeded)
	f.fake.Hold()
	bad := f.deploy(image("b"))
	op := f.kontinerOperation(bad)
	f.wantTargets("a") // while it runs
	back, err := f.rollback(good.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.fake.Finish(op, sdk.PhaseFailed, "not ready")
	f.wait(bad, operation.Failed)
	f.fake.Finish(f.kontinerOperation(back), sdk.PhaseFailed, "not ready either")
	if back = f.wait(back, operation.Failed); back.Reason != "The rollout failed: not ready either" {
		t.Errorf("reason %q", back.Reason)
	}
	if now := f.app(); now.Current.ID != good.ID || now.AutomaticDeploys {
		t.Errorf("got %+v", now)
	}
	if _, err := f.rollback(bad.ID); !errors.Is(err, ErrCannotRollBack) {
		t.Errorf("to one that never worked: %v", err)
	}
	list, err := Deployments(context.Background(), f.db, f.env, "web", "", 10)
	if err != nil || !slices.Equal([]string{list[0].RollbackTo, list[1].RollbackTo}, []string{good.ID, ""}) {
		t.Errorf("%+v, %v", list, err)
	}
}
