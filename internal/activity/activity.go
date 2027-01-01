// Package activity keeps the log of who changed what.
package activity

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner-cargo/internal/auth"
	"github.com/savana-id/kontiner-cargo/internal/database"
)

// Entry is one change.
type Entry struct {
	ID     int64     `json:"id"`
	At     time.Time `json:"at"`
	Tenant string    `json:"tenant,omitempty"`
	Action string    `json:"action"`
	Target string    `json:"target"`
	// Key made the change. Without one it was made on the command line.
	Key *Key `json:"key,omitempty"`
	// User is the name that the holder of the key sent. It is their word: only
	// the key is verified.
	User      string `json:"user,omitempty"`
	RequestID string `json:"requestId,omitempty"`
}

// Key names the key that made a change, as it was then.
type Key struct {
	ID   string    `json:"id"`
	Role auth.Role `json:"role"`
	Name string    `json:"name"`
}

// Record adds an entry. db is the transaction that makes the change, so that
// there is never one without the other.
func Record(ctx context.Context, db database.DB, e Entry) error {
	var key Key
	if e.Key != nil {
		key = *e.Key
	}
	_, err := db.Exec(ctx, `INSERT INTO activity
		(tenant, action, target, key_id, key_role, key_name, user_name, request_id)
		VALUES (nullif($1, ''), $2, $3, nullif($4, ''), nullif($5, ''), nullif($6, ''), nullif($7, ''), nullif($8, ''))`,
		e.Tenant, e.Action, e.Target, key.ID, string(key.Role), key.Name, e.User, e.RequestID)
	return err
}

// List returns up to limit entries, the newest first: those of one tenant, or
// all if tenant is empty. With before, only entries older than that ID.
func List(ctx context.Context, db database.DB, tenant string, before int64, limit int) ([]Entry, error) {
	rows, err := db.Query(ctx, `SELECT id, at, coalesce(tenant, ''), action, target, coalesce(key_id, ''),
			coalesce(key_role, ''), coalesce(key_name, ''), coalesce(user_name, ''), coalesce(request_id, '')
		FROM activity
		WHERE ($1 = '' OR tenant = $1) AND ($2 = 0 OR id < $2)
		ORDER BY id DESC LIMIT $3`, tenant, before, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Entry, error) {
		var e Entry
		var key Key
		err := row.Scan(&e.ID, &e.At, &e.Tenant, &e.Action, &e.Target, &key.ID, &key.Role, &key.Name, &e.User, &e.RequestID)
		if key.ID != "" {
			e.Key = &key
		}
		return e, err
	})
}
