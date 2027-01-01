// Package database connects to PostgreSQL and keeps its tables up to date.
package database

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations
var embedded embed.FS

// DB runs queries: the pool, or one transaction.
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// lockID is the advisory lock that lets one replica migrate at a time. The
// number means nothing, but every version must use the same one.
const lockID = 7_265_518_203

// maxConns is well below the 100 that PostgreSQL allows, for several replicas.
const maxConns = 20

// startTimeout is how long Open waits for a database that does not answer yet.
// At the first install, the node may still fetch the image of PostgreSQL.
const startTimeout = 5 * time.Minute

// Open connects to the database and applies the migrations that it lacks. If
// the database does not answer yet, Open waits for it.
func Open(ctx context.Context, url string, log *slog.Logger) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	if cfg.ConnConfig.ConnectTimeout == 0 {
		cfg.ConnConfig.ConnectTimeout = 10 * time.Second
	}
	// The default is as few as 4. A change holds one while it waits for GitHub.
	if !strings.Contains(url, "pool_max_conns") {
		cfg.MaxConns = maxConns
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	files, err := fs.Sub(embedded, "migrations")
	if err == nil {
		err = wait(ctx, pool, startTimeout, log)
	}
	if err == nil {
		err = migrate(ctx, pool, files, log)
	}
	if err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

// wait returns when the database answers. It asks each second, for at most
// limit. An answer that waiting does not change, such as a wrong password, ends
// it at once.
func wait(ctx context.Context, pool *pgxpool.Pool, limit time.Duration, log *slog.Logger) error {
	end := time.Now().Add(limit)
	for first := true; ; first = false {
		err := pool.Ping(ctx)
		if err == nil {
			return nil
		}
		// 57P03: PostgreSQL itself is starting or stopping.
		var answer *pgconn.PgError
		if ctx.Err() != nil || errors.As(err, &answer) && answer.Code != "57P03" || time.Now().After(end) {
			return errors.Join(errors.New("cannot connect to the database"), err)
		}
		if first {
			log.Warn("waiting for the database", "limit", limit.String(), "error", err.Error())
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

type migration struct {
	version  int
	name     string
	sql      string
	checksum string
}

var fileName = regexp.MustCompile(`^(\d{4})_[a-z0-9_]+\.sql$`)

// readMigrations returns the .sql files of files, in order.
func readMigrations(files fs.FS) ([]migration, error) {
	names, err := fs.Glob(files, "*.sql") // sorted
	if err != nil {
		return nil, err
	}
	var all []migration
	for i, name := range names {
		m := fileName.FindStringSubmatch(path.Base(name))
		if m == nil {
			return nil, fmt.Errorf("migration %s: the name must be like 0001_what_it_does.sql", name)
		}
		version, err := strconv.Atoi(m[1])
		if err != nil {
			return nil, err
		}
		if version != i+1 {
			return nil, fmt.Errorf("migration %s: expected number %04d", name, i+1)
		}
		b, err := fs.ReadFile(files, name)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(b)
		all = append(all, migration{version, name, string(b), hex.EncodeToString(sum[:])})
	}
	return all, nil
}

// migrate applies the migrations that the database lacks, all or none of them.
// A replica that starts at the same time waits, and then finds them applied.
func migrate(ctx context.Context, pool *pgxpool.Pool, files fs.FS, log *slog.Logger) error {
	all, err := readMigrations(files)
	if err != nil {
		return err
	}
	var applied []migration
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		// Released at the end of the transaction, also when the program dies.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", int64(lockID)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
			version    integer PRIMARY KEY,
			name       text NOT NULL,
			checksum   text NOT NULL,
			applied_at timestamptz NOT NULL DEFAULT now()
		)`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "SELECT version, checksum FROM schema_migrations")
		if err != nil {
			return err
		}
		have := map[int]string{}
		var version int
		var checksum string
		if _, err := pgx.ForEachRow(rows, []any{&version, &checksum}, func() error {
			have[version] = checksum
			return nil
		}); err != nil {
			return err
		}
		for _, m := range all {
			sum, ok := have[m.version]
			delete(have, m.version)
			if ok {
				if sum != m.checksum {
					return fmt.Errorf("migration %s was changed after it was applied", m.name)
				}
				continue
			}
			if _, err := tx.Exec(ctx, m.sql); err != nil {
				return fmt.Errorf("migration %s: %w", m.name, err)
			}
			if _, err := tx.Exec(ctx, "INSERT INTO schema_migrations (version, name, checksum) VALUES ($1, $2, $3)",
				m.version, m.name, m.checksum); err != nil {
				return err
			}
			applied = append(applied, m)
		}
		// An older version must be able to restart during an update, and to
		// come back after it.
		if len(have) > 0 {
			log.Warn("the database was used by a newer version", "unknownMigrations", len(have))
		}
		return nil
	})
	if err != nil {
		return errors.Join(errors.New("cannot prepare the database"), err)
	}
	for _, m := range applied {
		log.Info("migration applied", "name", m.name)
	}
	return nil
}
