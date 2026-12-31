package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/savana-id/kontiner-cargo/internal/activity"
	"github.com/savana-id/kontiner-cargo/internal/auth"
)

var errUsage = errors.New(`usage:
  kontiner-cargo                                 serve the API
  kontiner-cargo platform-key create NAME [TTL]  make a platform key, such as with TTL 2160h
  kontiner-cargo platform-key list
  kontiner-cargo platform-key revoke ID`)

// platformKey manages the platform keys. The API cannot: whoever has such a
// key controls every tenant, so making one needs access to the program.
func platformKey(ctx context.Context, db *pgxpool.Pool, args []string, out, info io.Writer) error {
	switch {
	case (len(args) == 2 || len(args) == 3) && args[0] == "create":
		var expiresAt *time.Time
		if len(args) == 3 {
			ttl, err := time.ParseDuration(args[2])
			if err != nil {
				return err
			}
			t := time.Now().Add(ttl)
			expiresAt = &t
		}
		var key auth.Key
		var secret string
		err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) (err error) {
			if key, secret, err = auth.NewKeys(tx).Create(ctx, "", auth.Platform, args[1], expiresAt); err != nil {
				return err
			}
			return activity.Record(ctx, tx, activity.Entry{Action: "key.create", Target: key.ID})
		})
		if err != nil {
			return err
		}
		fmt.Fprintf(info, "Made %s. Keep it on a server: whoever has it controls every tenant. It is not shown again.\n", key.ID)
		_, err = fmt.Fprintln(out, secret)
		return err
	case len(args) == 1 && args[0] == "list":
		all, err := auth.NewKeys(db).List(ctx, "")
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tNAME\tCREATED\tSTATUS")
		for _, k := range all {
			status := "active"
			switch {
			case k.RevokedAt != nil:
				status = "revoked"
			case k.ExpiresAt != nil && !k.ExpiresAt.After(time.Now()):
				status = "expired"
			case k.ExpiresAt != nil:
				status = "until " + k.ExpiresAt.Format(time.RFC3339)
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", k.ID, k.Name, k.CreatedAt.Format(time.RFC3339), status)
		}
		return w.Flush()
	case len(args) == 2 && args[0] == "revoke":
		err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			if err := auth.NewKeys(tx).Revoke(ctx, "", args[1]); err != nil {
				return err
			}
			return activity.Record(ctx, tx, activity.Entry{Action: "key.revoke", Target: args[1]})
		})
		if err != nil {
			return fmt.Errorf("platform key %s: %w", args[1], err)
		}
		return nil
	}
	return errUsage
}
