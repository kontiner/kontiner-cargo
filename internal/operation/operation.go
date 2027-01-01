// Package operation does work that takes longer than a request, such as a
// deploy. An operation is stored in the transaction of the request, and then
// done in short steps. Between two steps everything is in the database, so
// any replica can do the next one, also after a crash.
package operation

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner-cargo/internal/database"
	"github.com/savana-id/kontiner-cargo/internal/store"
)

// State of an operation.
type State string

// States. The last two are final.
const (
	Queued    State = "queued"
	Running   State = "running"
	Succeeded State = "succeeded"
	Failed    State = "failed"
)

// Operation is work for a tenant.
type Operation struct {
	ID     string `json:"id"`
	Tenant string `json:"tenant"`
	Kind   string `json:"kind"`
	Target string `json:"target"`
	State  State  `json:"state"`
	// Reason says why it failed.
	Reason     string     `json:"reason,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	StartedAt  *time.Time `json:"startedAt,omitempty"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`

	// Input is what was asked for, and Progress what the last step kept. They
	// are for the handler, and not shown.
	Input    json.RawMessage `json:"-"`
	Progress json.RawMessage `json:"-"`

	failures int
}

const columns = "id, tenant, kind, target, state, reason, created_at, started_at, finished_at, input, progress, failures"

func scan(row pgx.CollectableRow) (Operation, error) {
	var o Operation
	err := row.Scan(&o.ID, &o.Tenant, &o.Kind, &o.Target, &o.State, &o.Reason, &o.CreatedAt, &o.StartedAt, &o.FinishedAt,
		&o.Input, &o.Progress, &o.failures)
	return o, err
}

func one(ctx context.Context, db database.DB, sql string, args ...any) (Operation, error) {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return Operation{}, err
	}
	o, err := pgx.CollectExactlyOneRow(rows, scan)
	if errors.Is(err, pgx.ErrNoRows) {
		err = store.ErrNotFound
	}
	return o, err
}

// Start stores an operation, which begins after the ones before it with the
// same target. tx is the transaction of the request: if that fails, there is
// no operation.
func Start(ctx context.Context, tx pgx.Tx, tenant, kind, target string, input any) (Operation, error) {
	b, err := json.Marshal(input)
	if err != nil {
		return Operation{}, err
	}
	// Without the lock, an operation with a lower number could become visible
	// after a higher one has begun.
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", "operation "+tenant+" "+target); err != nil {
		return Operation{}, err
	}
	return one(ctx, tx, `INSERT INTO operations (id, tenant, kind, target, input) VALUES ($1, $2, $3, $4, $5)
		RETURNING `+columns, "op_"+strings.ToLower(rand.Text()), tenant, kind, target, b)
}

var idRE = regexp.MustCompile(`^op_[a-z0-9]+$`)

// ValidID reports whether id can be the ID of an operation.
func ValidID(id string) bool { return idRE.MatchString(id) }

// Get returns an operation of a tenant.
func Get(ctx context.Context, db database.DB, tenant, id string) (Operation, error) {
	if !ValidID(id) {
		return Operation{}, store.ErrNotFound
	}
	return one(ctx, db, "SELECT "+columns+" FROM operations WHERE tenant = $1 AND id = $2", tenant, id)
}

// List returns up to limit operations of a tenant, the newest first. With
// before, only the ones older than that operation.
func List(ctx context.Context, db database.DB, tenant, before string, limit int) ([]Operation, error) {
	rows, err := db.Query(ctx, "SELECT "+columns+` FROM operations
		WHERE tenant = $1 AND ($2 = '' OR seq < (SELECT seq FROM operations WHERE tenant = $1 AND id = $2))
		ORDER BY seq DESC LIMIT $3`, tenant, before, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scan)
}
