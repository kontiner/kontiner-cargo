package activity

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/savana-id/kontiner-cargo/internal/database"
	"github.com/savana-id/kontiner-cargo/internal/database/dbtest"
)

// open returns a database with an entry of each age in hours.
func open(t *testing.T, hours ...int) *pgxpool.Pool {
	t.Helper()
	db, err := database.Open(t.Context(), dbtest.URL(t), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	for _, h := range hours {
		if _, err := db.Exec(t.Context(), "INSERT INTO activity (at, action, target) VALUES (now() - $1 * interval '1 hour', 'x', $1::int::text)", h); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func left(t *testing.T, db *pgxpool.Pool) (targets []string) {
	t.Helper()
	list, err := List(t.Context(), db, "", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range list {
		targets = append(targets, e.Target)
	}
	return targets
}

func TestOldEntriesAreDeleted(t *testing.T) {
	// An old one can have a higher ID, and there is more than one batch.
	db := open(t, 100, 49, 47, 500, 49, 60, 0)
	n, err := deleteOld(t.Context(), db, 2, 2)
	if err != nil || n != 5 {
		t.Errorf("deleted %d, %v", n, err)
	}
	if got := left(t, db); !slices.Equal(got, []string{"0", "47"}) {
		t.Errorf("left: %v", got)
	}
}

func TestCleanGoesOnUntilTheEnd(t *testing.T) {
	db := open(t, 49, 1)
	ctx, cancel := context.WithCancel(t.Context())
	var logs bytes.Buffer
	done := make(chan struct{})
	go func() { defer close(done); Clean(ctx, db, slog.New(slog.NewTextHandler(&logs, nil)), 2) }()
	for end := time.Now().Add(10 * time.Second); len(left(t, db)) != 1; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("it does not begin at the start")
		}
	}
	select {
	case <-done:
		t.Error("it ended by itself")
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	<-done
	if !strings.Contains(logs.String(), "entries=1") || strings.Contains(logs.String(), "WARN") {
		t.Errorf("log: %s", &logs)
	}
}
