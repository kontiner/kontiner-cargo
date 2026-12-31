package registry

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner-cargo/internal/github"
	"github.com/savana-id/kontiner-cargo/internal/store"
)

// lifetime of a login. It is longer than that of the token, so that the token
// is remembered as used for as long as it is valid.
const lifetime = time.Hour

// Login is a permission to push the images of one tenant.
type Login struct {
	Registry string `json:"registry"`
	// Repository is what the names of the images begin with.
	Repository string    `json:"repository"`
	Username   string    `json:"username"`
	Password   string    `json:"password"`
	ExpiresAt  time.Time `json:"expiresAt"`
}

// Login exchanges a token of GitHub Actions, once.
func (r *Registry) Login(ctx context.Context, token string) (Login, error) {
	b, err := r.app.Verify(ctx, token, r.s.Audience)
	if err != nil {
		return Login{}, err
	}
	installation, tenant, err := r.app.Owner(ctx, r.db, b)
	if err != nil {
		return Login{}, err
	}
	l := Login{Registry: r.host, Repository: r.host + "/" + Project(tenant)}
	// Only while it is still linked, and an application of the tenant is built
	// from this branch. Whoever unlinks or disconnects it later ends this row.
	err = r.db.QueryRow(ctx, `INSERT INTO registry_logins (token, tenant, installation, repository, ref, run, expires_at)
		SELECT $1, tenant, id, $4, $7, $5, now() + $6 FROM (
			SELECT tenant, id FROM github_installations WHERE id = $3 AND tenant = $2 AND NOT suspended
				AND EXISTS (SELECT FROM sources WHERE tenant = $2 AND repository_id = $4 AND 'refs/heads/' || branch = $7 FOR SHARE) FOR SHARE) i
		RETURNING expires_at`, b.Token, tenant, installation, b.RepositoryID, b.Run, lifetime, b.Ref).Scan(&l.ExpiresAt)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Login{}, github.ErrNotLinked
	case errors.Is(store.Inserted(err), store.ErrExists):
		return Login{}, fmt.Errorf("%w: it was used before", github.ErrInvalidToken)
	case err != nil:
		return Login{}, err
	}

	if err := r.makeProject(ctx, tenant); err != nil {
		return Login{}, err
	}
	if err := r.checkQuota(ctx, Project(tenant)); err != nil {
		return Login{}, err
	}
	bot, err := r.makeRobot(ctx, Project(tenant), "build-"+strings.ToLower(rand.Text()), "Kontiner Cargo: "+b.Repository+", run "+b.Run, 1, "push", "pull")
	if err != nil {
		return Login{}, err
	}
	l.Username, l.Password = bot.Name, bot.Secret
	// Also if the request ended meanwhile: else nobody knows this robot.
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	tag, err := r.db.Exec(save, "UPDATE registry_logins SET robot = $2, username = $3 WHERE token = $1 AND expires_at > now()", b.Token, bot.ID, bot.Name)
	if err == nil && tag.RowsAffected() == 0 {
		err = github.ErrNotLinked // it was unlinked meanwhile
	}
	if err != nil {
		return Login{}, errors.Join(err, r.deleteRobot(save, bot.ID))
	}
	r.log.Info("registry login", "tenant", tenant, "repository", b.Repository, "run", b.Run, "robot", bot.ID)
	return l, nil
}

// Logout ends a login of the same run of the same repository. It is no error
// if there is none.
func (r *Registry) Logout(ctx context.Context, token, username string) error {
	b, err := r.app.Verify(ctx, token, r.s.Audience)
	if err != nil {
		return err
	}
	rows, err := r.db.Query(ctx, "SELECT token, robot FROM registry_logins WHERE repository = $1 AND run = $2 AND username = $3 AND robot IS NOT NULL",
		b.RepositoryID, b.Run, username)
	if err != nil {
		return err
	}
	return r.end(ctx, rows)
}

func (r *Registry) end(ctx context.Context, rows pgx.Rows) error {
	type login struct {
		Token string
		Robot int64
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[login])
	if err != nil {
		return err
	}
	var errs []error
	for _, l := range list {
		err := r.deleteRobot(ctx, l.Robot)
		if err == nil { // two replicas can do this at once
			_, err = r.db.Exec(ctx, "UPDATE registry_logins SET robot = NULL WHERE token = $1", l.Token)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// Clean ends the logins that expired, and forgets them once their token has
// expired too.
func (r *Registry) Clean(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	rows, err := r.db.Query(ctx, "SELECT token, robot FROM registry_logins WHERE expires_at <= now() AND robot IS NOT NULL ORDER BY expires_at LIMIT 100")
	if err != nil {
		return err
	}
	err = r.end(ctx, rows)
	// An unlink makes a login expire early, so this waits longer.
	_, err2 := r.db.Exec(ctx, "DELETE FROM registry_logins WHERE expires_at <= now() - $1::interval AND robot IS NULL", lifetime)
	return errors.Join(err, err2)
}

// Run cleans, replaces the accounts to pull, and deletes old images, every 30
// seconds until ctx ends.
func (r *Registry) Run(ctx context.Context) {
	for {
		if err := r.Clean(ctx); err != nil && ctx.Err() == nil {
			r.log.Warn("cannot delete robots of builds that ended", "error", err)
		}
		if err := r.RotatePulls(ctx); err != nil && ctx.Err() == nil {
			r.log.Warn("cannot replace or delete accounts to pull", "error", err)
		}
		if err := r.CleanImages(ctx); err != nil && ctx.Err() == nil {
			r.log.Warn("cannot delete old images", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
}
