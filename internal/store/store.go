// Package store has what the packages that keep things in the database share.
package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/savana-id/kontiner-cargo/internal/database"
)

// Errors.
var (
	ErrNotFound = errors.New("not found")
	ErrExists   = errors.New("the name is taken")
	ErrNotEmpty = errors.New("it is not empty")
)

// One runs a query for one row, whose columns are the fields of T in order.
// No row is ErrNotFound.
func One[T any](ctx context.Context, db database.DB, sql string, args ...any) (T, error) {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		var none T
		return none, err
	}
	v, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[T])
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return v, err
}

// Many is One for any number of rows.
func Many[T any](ctx context.Context, db database.DB, sql string, args ...any) ([]T, error) {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[T])
}

const (
	uniqueViolation     = "23505"
	foreignKeyViolation = "23503"
)

func violates(err error, code string) bool {
	var e *pgconn.PgError
	return errors.As(err, &e) && e.Code == code
}

// Inserted explains the error of an INSERT. A missing parent can also be one
// that was deleted a moment ago.
func Inserted(err error) error {
	switch {
	case violates(err, uniqueViolation):
		return ErrExists
	case violates(err, foreignKeyViolation):
		return ErrNotFound
	}
	return err
}

// Deleted explains the result of a DELETE of one row.
func Deleted(tag pgconn.CommandTag, err error) error {
	switch {
	case violates(err, foreignKeyViolation):
		return ErrNotEmpty
	case err == nil && tag.RowsAffected() == 0:
		return ErrNotFound
	}
	return err
}
