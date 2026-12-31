package registry

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner/sdk"

	"github.com/savana-id/kontiner-cargo/internal/application"
	"github.com/savana-id/kontiner-cargo/internal/link"
)

const (
	// pullDays is how long an account to pull works. It is replaced long before,
	// because without it an application cannot start on another node.
	pullDays   = 90
	pullRotate = 30 * 24 * time.Hour
	// pullGrace is for the pulls that run while an account is replaced.
	pullGrace = time.Hour
)

// Has reports whether an image is in this registry.
func (r *Registry) Has(image string) bool {
	host, _, _ := strings.Cut(image, "/")
	return r != nil && host == r.host
}

// due is true for an application whose account to pull is missing or old.
const due = `private_image AND NOT EXISTS (
	SELECT FROM pull_robots p WHERE p.box = applications.box AND p.delete_at IS NULL AND p.created_at > now() - $1::interval)`

// PreparePull makes sure that the Box of an application can pull its images
// from this registry, if it uses one.
func (r *Registry) PreparePull(ctx context.Context, box string) error {
	_, err := r.newPull(ctx, box, "FOR NO KEY UPDATE")
	return err
}

// newPull gives a Box a new account if that is due. Kontiner starts no rollout
// because of it: the next pull uses the new one.
func (r *Registry) newPull(ctx context.Context, box, lock string) (made bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	// Before the transaction, because this must stay if that fails.
	var tenant string
	err = r.db.QueryRow(ctx, "SELECT tenant FROM applications WHERE box = $2 AND "+due, pullRotate, box).Scan(&tenant)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	inKontiner, err := r.cluster.Tenant(ctx, r.db, tenant)
	if err != nil {
		return false, err
	}
	if err := r.makeProject(ctx, tenant); err != nil {
		return false, err
	}
	var failed error
	err = pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		// First the lock, then the question: a statement that waited for the
		// lock does not see the account that was made meanwhile.
		if _, err := tx.Exec(ctx, "SELECT FROM applications WHERE box = $1 "+lock, box); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, "SELECT tenant FROM applications WHERE box = $2 AND "+due+" "+lock, pullRotate, box).Scan(&tenant)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // it is not due, or another replica does it
		}
		if err != nil {
			return err
		}
		bot, err := r.makeRobot(ctx, Project(tenant), "pull-"+strings.ToLower(rand.Text()), "Kontiner Cargo: pulls for "+box, pullDays, "pull")
		if err != nil {
			return err
		}
		_, failed = inKontiner.PutSecret(ctx, box, application.PullSecret, sdk.SecretUpdate{Values: map[string][]byte{
			"registry": []byte(r.host), "username": []byte(bot.Name), "password": []byte(bot.Secret)}})
		if failed != nil {
			// Kontiner can have it although it did not say so. The old one
			// stays, and the next attempt replaces both.
			_, err := tx.Exec(ctx, "INSERT INTO pull_robots (robot, box, delete_at) VALUES ($1, $2, now() + $3)", bot.ID, box, pullGrace)
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE pull_robots SET delete_at = now() + $2 WHERE box = $1 AND delete_at IS NULL", box, pullGrace); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO pull_robots (robot, box) VALUES ($1, $2)", bot.ID, box); err != nil {
			return err
		}
		made = true
		return nil
	})
	return made && err == nil, errors.Join(err, failed)
}

// RotatePulls replaces the accounts that are old, and deletes those that are
// not used any more.
func (r *Registry) RotatePulls(ctx context.Context) error {
	var errs []error
	if r.cluster != nil {
		rows, err := r.db.Query(ctx, "SELECT box FROM applications WHERE NOT deleting AND "+due+" ORDER BY random() LIMIT 20", pullRotate)
		if err != nil {
			return err
		}
		boxes, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, box := range boxes {
			made, err := r.newPull(ctx, box, "FOR NO KEY UPDATE SKIP LOCKED")
			if err != nil && !errors.Is(err, link.ErrNotConnected) {
				errs = append(errs, fmt.Errorf("%s: %w", box, err))
			}
			if made {
				r.log.Info("account to pull replaced", "box", box)
			}
		}
	}

	rows, err := r.db.Query(ctx, `SELECT robot FROM pull_robots p
		WHERE delete_at <= now() OR NOT EXISTS (SELECT FROM applications WHERE box = p.box) ORDER BY created_at LIMIT 100`)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	robots, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	errs = append(errs, err)
	for _, id := range robots {
		err := r.deleteRobot(ctx, id)
		if err == nil {
			_, err = r.db.Exec(ctx, "DELETE FROM pull_robots WHERE robot = $1", id)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
