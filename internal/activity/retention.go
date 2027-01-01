package activity

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// batch is how many entries one statement deletes, so that none takes long.
const batch = 10_000

// Clean deletes the entries that are older than days, when it starts and then
// each day, until ctx ends. Several replicas can do this at once.
func Clean(ctx context.Context, db *pgxpool.Pool, log *slog.Logger, days int) {
	for {
		pause := 24 * time.Hour
		n, err := deleteOld(ctx, db, days, batch)
		if n > 0 {
			log.Info("old entries of the activity log deleted", "entries", n, "olderThanDays", days)
		}
		if err != nil && ctx.Err() == nil {
			log.Warn("cannot delete old entries of the activity log", "error", err)
			pause = time.Hour
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
	}
}

func deleteOld(ctx context.Context, db *pgxpool.Pool, days, batch int) (deleted int64, err error) {
	for {
		// A day is 24 hours, whatever the time zone of the database.
		tag, err := db.Exec(ctx, `DELETE FROM activity WHERE id IN (
			SELECT id FROM activity WHERE at < now() - $1 * interval '24 hours' ORDER BY id LIMIT $2 FOR UPDATE SKIP LOCKED)`, days, batch)
		if err != nil {
			return deleted, err
		}
		deleted += tag.RowsAffected()
		if tag.RowsAffected() < int64(batch) {
			return deleted, nil
		}
	}
}
