package operation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/savana-id/kontiner-cargo/internal/database"
	"github.com/savana-id/kontiner-cargo/internal/database/dbtest"
	"github.com/savana-id/kontiner-cargo/internal/store"
	"github.com/savana-id/kontiner-cargo/internal/tenant"
)

type fixture struct {
	*testing.T
	db *pgxpool.Pool
}

func setup(t *testing.T) fixture {
	t.Parallel()
	db, err := database.Open(context.Background(), dbtest.URL(t), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := pgx.BeginFunc(context.Background(), db, func(tx pgx.Tx) error {
		_, err := tenant.Create(context.Background(), tx, "acme", "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return fixture{t, db}
}

func (f fixture) start(kind, target string, input any) Operation {
	f.Helper()
	var op Operation
	if err := pgx.BeginFunc(context.Background(), f.db, func(tx pgx.Tx) (err error) {
		op, err = Start(context.Background(), tx, "acme", kind, target, input)
		return err
	}); err != nil {
		f.Fatal(err)
	}
	return op
}

// worker is fast, for tests.
func (f fixture) worker(handlers map[string]Handler) *Worker {
	w := NewWorker(f.db, slog.New(slog.DiscardHandler), handlers)
	w.Poll, w.backoff = 5*time.Millisecond, time.Millisecond
	return w
}

// run starts a worker and returns a function that stops it and waits.
func (f fixture) run(w *Worker) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	stop = func() { cancel(); <-done }
	f.Cleanup(stop)
	return stop
}

func (f fixture) get(op Operation) Operation {
	f.Helper()
	got, err := Get(context.Background(), f.db, "acme", op.ID)
	if err != nil {
		f.Fatal(err)
	}
	return got
}

func (f fixture) wait(op Operation, state State) Operation {
	f.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := f.get(op)
		if got.State == state {
			return got
		}
		if got.FinishedAt != nil || time.Now().After(deadline) {
			f.Fatalf("got %+v, want %s", got, state)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestStepsPassOnProgress(t *testing.T) {
	f := setup(t)
	op := f.start("count", "x", map[string]int{"to": 3})
	if op.State != Queued || op.StartedAt != nil {
		t.Errorf("new: %+v", op)
	}
	f.run(f.worker(map[string]Handler{"count": func(_ context.Context, op Operation) (Step, error) {
		var in struct{ To int }
		n := 0
		if err := json.Unmarshal(op.Input, &in); err != nil {
			return Step{}, err
		}
		if op.Progress != nil {
			if err := json.Unmarshal(op.Progress, &n); err != nil {
				return Step{}, err
			}
		}
		if n == in.To {
			return Done(), nil
		}
		return Again(0, n+1), nil
	}}))
	got := f.wait(op, Succeeded)
	if string(got.Progress) != "3" || got.StartedAt == nil || got.FinishedAt == nil {
		t.Errorf("got %+v", got)
	}
}

func TestFailShowsTheReason(t *testing.T) {
	f := setup(t)
	op := f.start("k", "x", nil)
	f.run(f.worker(map[string]Handler{"k": func(context.Context, Operation) (Step, error) { return Fail("no such image"), nil }}))
	if got := f.wait(op, Failed); got.Reason != "no such image" {
		t.Errorf("reason %q", got.Reason)
	}
}

func TestErrorsAreTriedAgainAndNotShown(t *testing.T) {
	f := setup(t)
	op := f.start("k", "x", nil)
	n := 0
	f.run(f.worker(map[string]Handler{"k": func(_ context.Context, op Operation) (Step, error) {
		switch n++; n {
		case 1:
			return Again(0, "kept"), nil
		case 2:
			return Step{}, errors.New("10.0.0.1 is down")
		case 3:
			panic("oops")
		}
		if string(op.Progress) != `"kept"` {
			return Fail("the progress is lost: " + string(op.Progress)), nil
		}
		return Done(), nil
	}}))
	if got := f.wait(op, Succeeded); got.Reason != "" {
		t.Errorf("reason %q", got.Reason)
	}
}

func TestGivesUp(t *testing.T) {
	f := setup(t)
	op := f.start("k", "x", nil)
	w := f.worker(map[string]Handler{"k": func(context.Context, Operation) (Step, error) { return Step{}, errors.New("10.0.0.1 is down") }})
	w.giveUp = 50 * time.Millisecond
	f.run(w)
	if got := f.wait(op, Failed); !strings.HasPrefix(got.Reason, "Given up") || strings.Contains(got.Reason, "10.0.0.1") {
		t.Errorf("reason %q", got.Reason)
	}
}

// Many workers, as with several replicas: one operation at a time for each
// target, in order, and different targets side by side.
func TestOrder(t *testing.T) {
	f := setup(t)
	var mu sync.Mutex
	busy, order, most := map[string]bool{}, map[string][]int{}, 0
	h := func(_ context.Context, op Operation) (Step, error) {
		var n int
		if err := json.Unmarshal(op.Input, &n); err != nil {
			return Step{}, err
		}
		mu.Lock()
		if op.Progress == nil {
			if busy[op.Target] {
				t.Errorf("%s: two operations at once", op.Target)
			}
			busy[op.Target] = true
			order[op.Target] = append(order[op.Target], n)
			running := 0
			for _, b := range busy {
				if b {
					running++
				}
			}
			most = max(most, running)
			mu.Unlock()
			return Again(20*time.Millisecond, true), nil
		}
		busy[op.Target] = false
		mu.Unlock()
		return Done(), nil
	}
	var last []Operation
	for n := range 5 {
		last = nil
		for _, target := range []string{"a", "b", "c"} {
			last = append(last, f.start("k", target, n))
		}
	}
	for range 3 {
		f.run(f.worker(map[string]Handler{"k": h}))
	}
	for _, op := range last {
		f.wait(op, Succeeded)
	}
	for target, got := range order {
		if !slices.Equal(got, []int{0, 1, 2, 3, 4}) {
			t.Errorf("%s: %v", target, got)
		}
	}
	if most < 2 {
		t.Error("different targets do not run side by side")
	}
}

// Numbers are given before a commit. If two requests for one target could both
// have one, the later could run first, and an old deploy could follow a new one.
func TestRequestsForOneTargetWait(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	begin := func() pgx.Tx {
		tx, err := f.db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(ctx) })
		return tx
	}
	first, second, other := begin(), begin(), begin()
	a, err := Start(ctx, first, "acme", "k", "x", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Start(ctx, other, "acme", "k", "y", nil); err != nil {
		t.Fatal(err) // another target does not wait
	}
	started := make(chan Operation, 1)
	go func() {
		op, err := Start(ctx, second, "acme", "k", "x", nil)
		if err != nil {
			t.Error(err)
		}
		started <- op
	}()
	select {
	case <-started:
		t.Fatal("the second request did not wait")
	case <-time.After(200 * time.Millisecond):
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	b := <-started
	if err := second.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	list, err := List(ctx, f.db, "acme", "", 10)
	if err != nil || len(list) != 2 || list[1].ID != a.ID || list[0].ID != b.ID {
		t.Errorf("got %+v, %v", list, err)
	}
}

func TestAnotherWorkerGoesOnAfterAStop(t *testing.T) {
	f := setup(t)
	op := f.start("k", "x", nil)
	started := make(chan struct{})
	stop := f.run(f.worker(map[string]Handler{"k": func(ctx context.Context, _ Operation) (Step, error) {
		close(started)
		<-ctx.Done()
		return Step{}, ctx.Err()
	}}))
	<-started
	stop()
	// The lease is a minute, so this passes only if the stop gave it back.
	f.run(f.worker(map[string]Handler{"k": func(_ context.Context, op Operation) (Step, error) {
		if op.failures != 0 {
			return Fail(fmt.Sprintf("the stop counts as %d failures", op.failures)), nil
		}
		return Done(), nil
	}}))
	f.wait(op, Succeeded)
}

// A worker that hangs or dies loses the operation, and cannot change it when
// it comes back.
func TestAnotherWorkerGoesOnAfterACrash(t *testing.T) {
	f := setup(t)
	op := f.start("k", "x", nil)
	started, comeBack := make(chan struct{}), make(chan struct{})
	lost := f.worker(map[string]Handler{"k": func(context.Context, Operation) (Step, error) {
		close(started)
		select {
		case <-comeBack:
		case <-t.Context().Done(): // the test failed
		}
		return Fail("from the lost worker"), nil
	}})
	lost.parallel, lost.lease = 1, 50*time.Millisecond
	stop := f.run(lost)
	<-started
	f.run(f.worker(map[string]Handler{"k": func(context.Context, Operation) (Step, error) { return Again(100*time.Millisecond, 1), nil }}))
	for f.get(op).Progress == nil {
		time.Sleep(5 * time.Millisecond)
	}
	close(comeBack)
	stop()
	if got := f.get(op); got.State != Running || got.Reason != "" {
		t.Errorf("the lost worker changed it: %+v", got)
	}
}

func TestUnknownKindsAreLeftAlone(t *testing.T) {
	f := setup(t)
	newer := f.start("newer", "x", nil)
	known := f.start("k", "y", nil)
	f.run(f.worker(map[string]Handler{"k": func(context.Context, Operation) (Step, error) { return Done(), nil }}))
	f.wait(known, Succeeded)
	if got := f.get(newer); got.State != Queued {
		t.Errorf("got %+v", got)
	}
}

func TestTenantWithWorkIsNotDeleted(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	op := f.start("k", "x", nil)
	del := func() error {
		return pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error { _, err := tenant.Delete(ctx, tx, "acme"); return err })
	}
	if err := del(); !errors.Is(err, store.ErrNotEmpty) {
		t.Fatalf("got %v", err)
	}
	f.run(f.worker(map[string]Handler{"k": func(context.Context, Operation) (Step, error) { return Done(), nil }}))
	f.wait(op, Succeeded)
	if err := del(); err != nil {
		t.Error(err)
	}
}

// What Finished stores is stored once, with the end of the operation or not
// at all.
func TestFinished(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	if _, err := f.db.Exec(ctx, "CREATE TABLE ended (id text, state text, reason text)"); err != nil {
		t.Fatal(err)
	}
	good, bad := f.start("good", "x", nil), f.start("bad", "y", nil)
	var mu sync.Mutex
	broken := true
	w := f.worker(map[string]Handler{
		"good": func(_ context.Context, op Operation) (Step, error) {
			if op.Progress == nil {
				return Again(0, 1), nil
			}
			return Done(), nil
		},
		"bad": func(context.Context, Operation) (Step, error) { return Fail("why"), nil },
	})
	w.lease = 200 * time.Millisecond
	w.Finished = func(ctx context.Context, tx pgx.Tx, op Operation) error {
		mu.Lock()
		defer mu.Unlock()
		fail := op.ID == bad.ID && broken
		if fail {
			broken, op.Reason = false, "must not stay"
		}
		if _, err := tx.Exec(ctx, "INSERT INTO ended VALUES ($1, $2, $3)", op.ID, string(op.State), op.Reason); err != nil {
			return err
		}
		if fail {
			return errors.New("broken once")
		}
		return nil
	}
	f.run(w)
	f.wait(good, Succeeded)
	f.wait(bad, Failed)
	var got string
	if err := f.db.QueryRow(ctx, "SELECT string_agg(id || ' ' || state || ' ' || reason, ',' ORDER BY state DESC) FROM ended").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := good.ID + " succeeded ," + bad.ID + " failed why"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
