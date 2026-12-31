package main

import (
	"context"
	"log/slog"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/savana-id/kontiner-cargo/internal/database"
	"github.com/savana-id/kontiner-cargo/internal/database/dbtest"
)

// TestProgramCleansTheActivityLog runs the program with an entry that is 100
// days old.
func TestProgramCleansTheActivityLog(t *testing.T) {
	for days, want := range map[string]int{"": 0, "99": 0, "101": 1, "forever": 1} {
		url := dbtest.URL(t)
		ctx := context.Background()
		db, err := database.Open(ctx, url, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(db.Close)
		if _, err := db.Exec(ctx, "INSERT INTO activity (at, action, target) VALUES (now() - interval '100 days', 'x', 'old')"); err != nil {
			t.Fatal(err)
		}
		t.Setenv("KONTINER_CARGO_DATABASE_URL", url)
		t.Setenv("KONTINER_CARGO_LISTEN", "127.0.0.1:0")
		t.Setenv("KONTINER_CARGO_ACTIVITY_DAYS", days)
		args := os.Args
		os.Args = []string{"kontiner-cargo"}
		done := make(chan error, 1)
		go func() { done <- run() }()
		n := 0
		// Where it must stay, this gives the program the time to do it wrong.
		for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if err := db.QueryRow(ctx, "SELECT count(*) FROM activity").Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n == 0 {
				break
			}
		}
		if n != want {
			t.Errorf("%q: %d entries are left, want %d", days, n, want)
		}
		select {
		case err := <-done:
			t.Fatalf("%q: the program ended: %v", days, err)
		default:
		}
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Errorf("%q: %v", days, err)
		}
		os.Args = args
	}
}
