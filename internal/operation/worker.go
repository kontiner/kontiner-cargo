package operation

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/savana-id/kontiner-cargo/internal/store"
)

// Step is how a step of an operation ended.
type Step struct {
	state    State
	reason   string
	after    time.Duration
	progress any
}

// Done ends the operation with success.
func Done() Step { return Step{state: Succeeded} }

// Fail ends the operation. The customer sees the reason.
func Fail(reason string) Step { return Step{state: Failed, reason: reason} }

// Again asks for another step after a pause, which gets progress.
func Again(after time.Duration, progress any) Step {
	return Step{state: Running, after: after, progress: progress}
}

// Handler does one step of an operation. It must be short, and look for what
// takes long in a later step. A step can be done twice, such as after a crash,
// so what it does elsewhere must be safe to repeat, such as with the ID of the
// operation as an idempotency key.
//
// An error means that the step could not be done now. It is logged and not
// shown, and the step is tried again.
type Handler func(ctx context.Context, op Operation) (Step, error)

// Worker does the steps of operations. Each replica has one.
type Worker struct {
	// Poll is the pause between two looks for work, if there was none. Tests
	// shorten it before Run.
	Poll time.Duration
	// Finished, if set before Run, is called when an operation ends, with its
	// last state. tx also saves that state, so what it stores there is stored
	// once. If it fails, the last step is done again.
	Finished func(ctx context.Context, tx pgx.Tx, op Operation) error

	db       *pgxpool.Pool
	log      *slog.Logger
	handlers map[string]Handler
	kinds    []string

	parallel int
	lease    time.Duration // after this, a step counts as lost
	giveUp   time.Duration // for operations whose steps only return errors
	backoff  time.Duration // after the first error; doubles up to a minute
}

// NewWorker returns a worker for the kinds of operations in handlers. It
// leaves others alone: they can be of a newer version, during an update.
func NewWorker(db *pgxpool.Pool, log *slog.Logger, handlers map[string]Handler) *Worker {
	w := &Worker{db: db, log: log, handlers: handlers, parallel: 4,
		Poll: time.Second, lease: time.Minute, giveUp: time.Hour, backoff: time.Second}
	for kind := range handlers {
		w.kinds = append(w.kinds, kind)
	}
	return w
}

// Run works until ctx ends, and returns when no step runs any more.
func (w *Worker) Run(ctx context.Context) {
	if len(w.kinds) == 0 {
		return
	}
	var wg sync.WaitGroup
	for range w.parallel {
		wg.Go(func() {
			for ctx.Err() == nil {
				worked, err := w.work(ctx)
				if err != nil && ctx.Err() == nil {
					w.log.Error("cannot work on operations", "error", err)
				}
				if worked && err == nil {
					continue // there can be more
				}
				select {
				case <-ctx.Done():
				case <-time.After(w.Poll):
				}
			}
		})
	}
	wg.Wait()
}

// work does one step that is due, if there is one.
func (w *Worker) work(ctx context.Context) (bool, error) {
	lease := rand.Text()
	// Not cancelled when the program stops: PostgreSQL can finish a statement
	// that is cancelled, and then the operation would wait for the end of the lease.
	claim, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer done()
	op, err := one(claim, w.db, `UPDATE operations SET state = 'running', started_at = coalesce(started_at, now()),
			lease = $1, leased_until = now() + $2
		WHERE id = (
			SELECT id FROM operations o
			WHERE finished_at IS NULL AND due_at <= now() AND (leased_until IS NULL OR leased_until < now()) AND kind = ANY ($3)
				AND NOT EXISTS (SELECT FROM operations e WHERE e.finished_at IS NULL
					AND e.tenant = o.tenant AND e.target = o.target AND e.seq < o.seq)
			ORDER BY due_at, seq LIMIT 1
			FOR UPDATE SKIP LOCKED)
		RETURNING `+columns, lease, w.lease, w.kinds)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	step, err := w.step(ctx, op)
	// Also saved when the program stops, so that another replica can go on at
	// once instead of after the lease.
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	failures := 0
	switch {
	case err == nil:
	case ctx.Err() != nil: // stopping: not the fault of the step
		step, failures = Step{state: Running}, op.failures
	default:
		failures = op.failures + 1
		w.log.Warn("step failed", "operation", op.ID, "kind", op.Kind, "failures", failures, "error", err)
		if op.StartedAt != nil && time.Since(*op.StartedAt) > w.giveUp {
			step = Fail(fmt.Sprintf("Given up after %s of errors. Ask the operator, with the ID of this operation.", w.giveUp))
		} else {
			step = Step{state: Running, after: min(w.backoff<<min(failures-1, 10), time.Minute)}
		}
	}
	return true, w.save(save, op, lease, step, failures)
}

// step calls the handler and turns a panic into an error.
func (w *Worker) step(ctx context.Context, op Operation) (step Step, err error) {
	// It must end before another worker may take over.
	ctx, cancel := context.WithTimeout(ctx, w.lease*3/4)
	defer cancel()
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v\n%s", p, debug.Stack())
		}
	}()
	return w.handlers[op.Kind](ctx, op)
}

func (w *Worker) save(ctx context.Context, op Operation, lease string, step Step, failures int) error {
	var progress []byte // none: keep what there is
	if step.progress != nil {
		var err error
		if progress, err = json.Marshal(step.progress); err != nil {
			return err
		}
	}
	saved := false
	err := pgx.BeginFunc(ctx, w.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE operations SET state = $3, reason = $4, progress = coalesce($5, progress), failures = $6,
				due_at = now() + $7, lease = NULL, leased_until = NULL,
				finished_at = CASE WHEN $3 IN ('succeeded', 'failed') THEN now() END
			WHERE id = $1 AND lease = $2`, op.ID, lease, string(step.state), step.reason, progress, failures, step.after)
		saved = err == nil && tag.RowsAffected() > 0
		if !saved || w.Finished == nil || step.state != Succeeded && step.state != Failed {
			return err
		}
		op.State, op.Reason = step.state, step.reason
		return w.Finished(ctx, tx, op)
	})
	if err != nil {
		return fmt.Errorf("save operation %s: %w", op.ID, err)
	}
	if !saved {
		// Another worker did the step again, and what it found counts.
		w.log.Warn("a step took longer than its lease", "operation", op.ID, "kind", op.Kind)
	}
	return nil
}
