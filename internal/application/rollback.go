package application

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner-cargo/internal/database"
	"github.com/savana-id/kontiner-cargo/internal/store"
)

// ErrCannotRollBack is the answer to a rollback to a deployment that
// RollbackTargets does not have.
var ErrCannotRollBack = errors.New("this deployment is not one to roll back to")

// KeptImages is to how many images an application can go back, beside the one
// in use.
const KeptImages = 5

// RollbackTargets returns the deployments to which an application can go back,
// the newest first: for each of the last images that worked, the last
// deployment of it. Without this, a few changes of variables, which deploy the
// same image again, would leave nothing to go back to.
//
// The image of the last deployment is not one of them, also if that failed or
// still waits. The image in use then is one: going back to it replaces the
// last deployment.
func RollbackTargets(ctx context.Context, db database.DB, e Environment, name string) ([]Deployment, error) {
	a, err := find(ctx, db, e, name, "")
	if err != nil {
		return nil, err
	}
	return rollbackTargets(ctx, db, a)
}

func rollbackTargets(ctx context.Context, db database.DB, a Application) ([]Deployment, error) {
	// The digest says what an image is. The name before it can differ.
	return store.Many[Deployment](ctx, db, `WITH worked AS (
			SELECT max(d.seq) AS seq, split_part(d.image, '@', 2) AS digest
			FROM deployments d JOIN operations o ON o.id = d.operation
			WHERE d.box = $1 AND o.state = 'succeeded'
			GROUP BY digest ORDER BY seq DESC LIMIT $2)
		`+deployments+` AND d.seq IN (SELECT seq FROM worked WHERE digest <> (
			SELECT split_part(image, '@', 2) FROM deployments WHERE box = $1 ORDER BY seq DESC LIMIT 1))
		ORDER BY d.seq DESC`, a.box, KeptImages+1)
}

// Rollback deploys the image of an earlier deployment again, with the
// variables and settings of today, and stops automatic deploys. An old
// password does not come back this way.
func Rollback(ctx context.Context, tx pgx.Tx, e Environment, name, to string) (Deployment, error) {
	a, err := forChange(ctx, tx, e, name)
	if err != nil {
		return Deployment{}, err
	}
	target, err := GetDeployment(ctx, tx, e, name, to)
	if err != nil {
		return Deployment{}, err
	}
	targets, err := rollbackTargets(ctx, tx, a)
	if err != nil {
		return Deployment{}, err
	}
	// It can be an older deployment of an image that is there.
	ok := false
	for _, t := range targets {
		ok = ok || digest(t.Image) == digest(target.Image)
	}
	if !ok {
		return Deployment{}, ErrCannotRollBack
	}
	if _, err := tx.Exec(ctx, "UPDATE applications SET automatic_deploys = false WHERE box = $1", a.box); err != nil {
		return Deployment{}, err
	}
	return deploy(ctx, tx, e, a, target.Image, target.ID)
}

// SetAutomaticDeploys turns automatic deploys on or off.
func SetAutomaticDeploys(ctx context.Context, tx pgx.Tx, e Environment, name string, on bool) (Application, error) {
	a, err := forChange(ctx, tx, e, name)
	if err != nil {
		return a, err
	}
	if a, err = one(ctx, tx, "UPDATE applications SET automatic_deploys = $2 WHERE box = $1 RETURNING "+columns, a.box, on); err != nil {
		return a, err
	}
	return a, a.addCurrent(ctx, tx)
}
