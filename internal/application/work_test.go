package application

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/savana-id/kontiner/sdk"

	"github.com/kontiner/kontiner-cargo/internal/database"
	"github.com/kontiner/kontiner-cargo/internal/database/dbtest"
	"github.com/kontiner/kontiner-cargo/internal/kontiner/kontinertest"
	"github.com/kontiner/kontiner-cargo/internal/link"
	"github.com/kontiner/kontiner-cargo/internal/operation"
	"github.com/kontiner/kontiner-cargo/internal/store"
	"github.com/kontiner/kontiner-cargo/internal/tenant"
)

var update = flag.Bool("update", false, "write testdata")

func image(c string) string { return "registry.example.com/shop/web@sha256:" + strings.Repeat(c, 64) }

// scripts/contract.sh sends such a manifest to the real Kontiner.
func TestManifest(t *testing.T) {
	got, err := manifest(Environment{"acme", "shop", "production"}, Application{Name: "shop", Settings: public, box: "cargo-shop-abc", privateImage: true, subdomain: "shop-web", domain: "apps.example.com"}, image("a"), []Variable{
		{Name: "API_KEY", Secret: true, ref: "var-abc"}, {Name: "LOG_LEVEL", Value: new("info")}})
	if err != nil {
		t.Fatal(err)
	}
	const file = "testdata/manifest.yaml"
	if *update {
		if err := os.WriteFile(file, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("got\n%s\nwant\n%s\nIf this is right, run go test ./internal/application -run TestManifest -update", got, want)
	}
}

type fixture struct {
	*testing.T
	db   *pgxpool.Pool
	all  *link.Cluster
	fake *kontinertest.Fake // the tenant acme in it
	env  Environment
}

// setup makes the application web and starts a worker.
func setup(t *testing.T) fixture {
	t.Parallel()
	ctx := context.Background()
	log := slog.New(slog.DiscardHandler)
	db, err := database.Open(ctx, dbtest.URL(t), log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	fake := kontinertest.NewCluster()
	f := fixture{t, db, link.New(fake), fake.Of("acme"), Environment{"acme", "shop", "production"}}
	f.do(func(tx pgx.Tx) error {
		_, err1 := tenant.Create(ctx, tx, "acme", "")
		_, err2 := tenant.CreateProject(ctx, tx, "acme", "shop", "")
		_, err3 := tenant.CreateEnvironment(ctx, tx, "acme", "shop", "production")
		_, err4 := Create(ctx, tx, f.all, f.env, "web", Defaults, "")
		_, err5 := f.all.Connect(ctx, tx, "acme", false, nil)
		return errors.Join(err1, err2, err3, err4, err5)
	})
	work, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		w := operation.NewWorker(db, log, handlers(db, log, f.all, nil, 10*time.Millisecond))
		w.Poll = 20 * time.Millisecond
		w.Run(work)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return f
}

func (f fixture) do(change func(pgx.Tx) error) {
	f.Helper()
	if err := pgx.BeginFunc(context.Background(), f.db, change); err != nil {
		f.Fatal(err)
	}
}

func (f fixture) deploy(image string) (d Deployment) {
	f.Helper()
	f.do(func(tx pgx.Tx) (err error) {
		d, err = Deploy(context.Background(), tx, f.env, "web", image)
		return err
	})
	return d
}

func (f fixture) eventually(what string, ok func() bool) {
	f.Helper()
	for end := time.Now().Add(15 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			f.Fatalf("timeout: %s", what)
		}
	}
}

func (f fixture) wait(d Deployment, state operation.State) Deployment {
	f.Helper()
	var now Deployment
	f.eventually("deployment is "+string(state), func() bool {
		var err error
		if now, err = GetDeployment(context.Background(), f.db, f.env, "web", d.ID); err != nil {
			f.Fatal(err)
		}
		if now.FinishedAt != nil && now.State != state {
			f.Fatalf("got %+v, want %s", now, state)
		}
		return now.State == state
	})
	return now
}

func (f fixture) app() Application {
	f.Helper()
	a, err := Get(context.Background(), f.db, f.env, "web")
	if err != nil {
		f.Fatal(err)
	}
	return a
}

// kontinerOperation waits until a deployment has reached Kontiner.
func (f fixture) kontinerOperation(d Deployment) (id string) {
	f.Helper()
	f.eventually("Kontiner has the deployment", func() bool {
		return f.db.QueryRow(context.Background(), "SELECT progress->>'operation' FROM operations WHERE id = $1 AND progress IS NOT NULL",
			d.Operation).Scan(&id) == nil
	})
	return id
}

func TestDeploy(t *testing.T) {
	f := setup(t)
	if a := f.app(); a.Current != nil {
		t.Errorf("before: %+v", a.Current)
	}
	first := f.deploy(image("a"))
	f.wait(first, operation.Succeeded)
	box := f.app().box
	if m := f.fake.Manifest(box); !strings.Contains(m, image("a")) {
		t.Errorf("manifest:\n%s", m)
	}
	second := f.deploy(image("b"))
	f.wait(second, operation.Succeeded)
	if a := f.app(); a.Current == nil || a.Current.ID != second.ID || !strings.Contains(f.fake.Manifest(box), image("b")) {
		t.Errorf("after: %+v", a.Current)
	}
}

func TestSettingsAreUsedByTheNextDeployment(t *testing.T) {
	f := setup(t)
	f.wait(f.deploy(image("a")), operation.Succeeded)
	f.do(func(tx pgx.Tx) error {
		_, err := Update(context.Background(), tx, f.all, f.env, "web", func(s *Settings) error { s.Port, s.Replicas = 3000, 3; return nil })
		return err
	})
	box := f.app().box
	if m := f.fake.Manifest(box); strings.Contains(m, "3000") {
		t.Error("they are used at once")
	}
	d := f.deploy("") // the same image
	f.wait(d, operation.Succeeded)
	if m := f.fake.Manifest(box); d.Image != image("a") || !strings.Contains(m, "targetPort: 3000") || !strings.Contains(m, "replicas: 3") {
		t.Errorf("image %s, manifest:\n%s", d.Image, m)
	}
}

func TestFailedRollout(t *testing.T) {
	f := setup(t)
	good := f.deploy(image("a"))
	f.wait(good, operation.Succeeded)
	f.fake.Hold()
	bad := f.deploy(image("b"))
	op := f.kontinerOperation(bad)
	f.wait(bad, operation.Running)
	f.fake.Finish(op, sdk.PhaseFailed, "not ready; restored revision 1")
	if d := f.wait(bad, operation.Failed); d.Reason != "The rollout failed: not ready; restored revision 1" {
		t.Errorf("reason %q", d.Reason)
	}
	if a := f.app(); a.Current == nil || a.Current.ID != good.ID {
		t.Errorf("current: %+v", a.Current)
	}
}

func TestDeployWhileKontinerIsAway(t *testing.T) {
	f := setup(t)
	f.fake.Fail(&sdk.TransportError{Err: errors.New("10.0.0.1: no route")})
	d := f.deploy(image("a"))
	f.wait(d, operation.Running)
	f.fake.Fail(nil)
	if d = f.wait(d, operation.Succeeded); d.Reason != "" {
		t.Errorf("reason %q", d.Reason)
	}
}

func TestDeployThatKontinerRefuses(t *testing.T) {
	f := setup(t)
	f.fake.Fail(&sdk.APIError{Status: http.StatusBadRequest, Code: "invalid", Message: "over the limit", Problems: []string{"memory: needs 1Gi, 512Mi is left"}})
	d := f.wait(f.deploy(image("a")), operation.Failed)
	if want := "Kontiner refused it: over the limit; memory: needs 1Gi, 512Mi is left"; d.Reason != want {
		t.Errorf("got %q, want %q", d.Reason, want)
	}
}

func TestDelete(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.fake.Hold()
	running := f.deploy(image("a"))
	op := f.kontinerOperation(running)
	f.do(func(tx pgx.Tx) error { _, err := Delete(ctx, tx, f.env, "web"); return err })
	if a := f.app(); !a.Deleting {
		t.Error("not marked")
	}
	for what, change := range map[string]func(pgx.Tx) error{
		"deploy": func(tx pgx.Tx) error { _, err := Deploy(ctx, tx, f.env, "web", image("b")); return err },
		"delete": func(tx pgx.Tx) error { _, err := Delete(ctx, tx, f.env, "web"); return err },
		"update": func(tx pgx.Tx) error {
			_, err := Update(ctx, tx, f.all, f.env, "web", func(*Settings) error { return nil })
			return err
		},
	} {
		if err := pgx.BeginFunc(ctx, f.db, change); !errors.Is(err, ErrDeleting) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if n := len(f.fake.Boxes()); n != 1 {
		t.Errorf("%d Boxes: the delete did not wait for the deployment", n)
	}
	f.fake.Finish(op, sdk.PhaseSucceeded, "")
	f.eventually("the Box is gone", func() bool { return len(f.fake.Boxes()) == 0 })
	if a := f.app(); !a.Deleting {
		t.Error("forgotten before Kontiner is done")
	}
	var del string
	f.eventually("the delete has reached Kontiner", func() bool {
		return f.db.QueryRow(ctx, "SELECT progress->>'operation' FROM operations WHERE kind = 'application.delete' AND progress IS NOT NULL").Scan(&del) == nil
	})
	f.fake.Finish(del, sdk.PhaseSucceeded, "")
	f.eventually("the application is gone", func() bool {
		_, err := Get(ctx, f.db, f.env, "web")
		return errors.Is(err, store.ErrNotFound)
	})
	// Nothing is left that keeps the environment or the tenant.
	f.eventually("the tenant can be deleted", func() bool {
		return pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error {
			err := errors.Join(tenant.DeleteEnvironment(ctx, tx, "acme", "shop", "production"), tenant.DeleteProject(ctx, tx, "acme", "shop"))
			_, last := tenant.Delete(ctx, tx, "acme")
			return errors.Join(err, last)
		}) == nil
	})
}

func TestDeleteBeforeTheFirstDeployment(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	old := f.app().box
	f.do(func(tx pgx.Tx) error { _, err := Delete(ctx, tx, f.env, "web"); return err })
	f.eventually("the application is gone", func() bool {
		_, err := Get(ctx, f.db, f.env, "web")
		return errors.Is(err, store.ErrNotFound)
	})
	// The name can be used again, and gets another Box.
	f.do(func(tx pgx.Tx) error { _, err := Create(ctx, tx, f.all, f.env, "web", Defaults, ""); return err })
	if f.app().box == old {
		t.Error("the same Box")
	}
}

// Kontiner puts the tenant before the name, and 63 characters are the most.
func TestNewBox(t *testing.T) {
	long := strings.Repeat("a", 30)
	for _, c := range []struct{ tenant, name, want string }{
		{"acme", "web", "cargo-web-"},
		{"acme", long, "cargo-" + long + "-"},
		{long, long, "cargo-aaaaaaaa-"},
		{long, "a234567-9", "cargo-a234567-"},
	} {
		box := newBox(c.tenant, c.name)
		if !strings.HasPrefix(box, c.want) || len(box) != len(c.want)+12 || len("ktn-"+c.tenant+"--"+box) > 63 {
			t.Errorf("%s in %s: got %s", c.name, c.tenant, box)
		}
	}
}

func TestTenantThatIsNotConnected(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.wait(f.deploy(image("a")), operation.Succeeded)
	if _, err := f.db.Exec(ctx, "UPDATE cluster_tenants SET cluster = 'another'"); err != nil {
		t.Fatal(err)
	}
	d := f.wait(f.deploy(image("b")), operation.Failed)
	if !strings.Contains(d.Reason, "not connected") {
		t.Errorf("got %q", d.Reason)
	}
	var op operation.Operation
	f.do(func(tx pgx.Tx) (err error) { op, err = Delete(ctx, tx, f.env, "web"); return err })
	time.Sleep(200 * time.Millisecond)
	if now, err := operation.Get(ctx, f.db, "acme", op.ID); err != nil || now.State == operation.Failed || len(f.fake.Boxes()) != 1 {
		t.Errorf("the delete does not wait: %+v, %v", now, err)
	}
	if _, err := f.db.Exec(ctx, "UPDATE cluster_tenants SET cluster = 'sha256:test'"); err != nil {
		t.Fatal(err)
	}
	f.eventually("the Box is deleted", func() bool { return len(f.fake.Boxes()) == 0 })
}

// The limit of the Box is what it needs, and has room for both revisions while
// one replaces the other.
func TestLimitOfTheBox(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	want := func(cpu, memory, storage string) {
		t.Helper()
		l, err := f.fake.GetBoxLimits(ctx, f.fake.Boxes()[0])
		if err != nil || l.CPU != cpu || l.Memory != memory || l.Storage != storage {
			t.Errorf("got %+v, %v, want %s %s %s", l, err, cpu, memory, storage)
		}
	}
	change := func(replicas, memory int) {
		t.Helper()
		f.do(func(tx pgx.Tx) error {
			_, err := Update(ctx, tx, f.all, f.env, "web", func(s *Settings) error { s.Replicas, s.MemoryMiB = replicas, memory; return nil })
			return err
		})
	}
	f.wait(f.deploy(image("a")), operation.Succeeded)
	want("500m", "512Mi", "1024Mi")
	change(3, 256)
	want("500m", "512Mi", "1024Mi") // nothing changes before a deployment
	f.wait(f.deploy(image("a")), operation.Succeeded)
	want("1500m", "768Mi", "3072Mi")
	change(1, 1024)
	f.fake.Hold()
	d := f.deploy(image("b"))
	f.eventually("the rollout runs", func() bool { return strings.Contains(f.fake.Manifest(f.fake.Boxes()[0]), image("b")) })
	want("1500m", "1024Mi", "3072Mi")
	f.fake.Release()
	f.wait(d, operation.Succeeded)
	want("500m", "1024Mi", "1024Mi")

	// Less quota than it needs: it runs on, but cannot grow.
	if _, err := f.fake.SetTenantQuota(ctx, sdk.TenantQuota{CPUMillis: 600, MemBytes: 1 << 30}); err != nil {
		t.Fatal(err)
	}
	err := pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error {
		_, err := Update(ctx, tx, f.all, f.env, "web", func(s *Settings) error { s.Replicas = 2; return nil })
		return err
	})
	if over := OverQuota(""); !errors.As(err, &over) || !strings.Contains(err.Error(), "1000m of CPU, and 600m is left; 2048 MiB of memory, and 1024 MiB is left.") {
		t.Errorf("got %v", err)
	}
	// Somebody took the room after the settings were accepted.
	if _, err := f.db.Exec(ctx, "UPDATE applications SET replicas = 2"); err != nil {
		t.Fatal(err)
	}
	d = f.wait(f.deploy(image("c")), operation.Failed)
	if !strings.Contains(d.Reason, "Kontiner refused it") {
		t.Errorf("got %q", d.Reason)
	}

	box := f.fake.Boxes()[0]
	f.do(func(tx pgx.Tx) error { _, err := Delete(ctx, tx, f.env, "web"); return err })
	f.eventually("the application is gone", func() bool {
		_, err := Get(ctx, f.db, f.env, "web")
		return errors.Is(err, store.ErrNotFound)
	})
	if l, err := f.fake.GetBoxLimits(ctx, box); err != nil || l.CPU != "" || l.Memory != "" || l.Storage != "" {
		t.Errorf("the limits stay: %+v, %v", l, err)
	}
}
