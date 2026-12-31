package application

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/savana-id/kontiner/sdk"

	"github.com/savana-id/kontiner-cargo/internal/link"
	"github.com/savana-id/kontiner-cargo/internal/operation"
	"github.com/savana-id/kontiner-cargo/internal/webhook"
)

// Types of the events that the website is told.
const (
	DeploymentSucceeded = "deployment.succeeded"
	DeploymentFailed    = "deployment.failed"
	VolumeAlmostFull    = "volume.almost_full"
)

type deploymentEvent struct {
	Tenant      string `json:"tenant"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Application string `json:"application"`
	Deployment  string `json:"deployment"`
	Image       string `json:"image"`
	RollbackTo  string `json:"rollbackTo,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

type volumeEvent struct {
	Tenant      string `json:"tenant"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Database    string `json:"database"`
	UsedBytes   uint64 `json:"usedBytes"`
	LimitBytes  uint64 `json:"limitBytes"`
}

// Finished records the event of a deployment that ended. It is for
// operation.Worker, and does nothing for other operations.
func Finished(ctx context.Context, tx pgx.Tx, op operation.Operation) error {
	if op.Kind != deployKind {
		return nil
	}
	e := deploymentEvent{Reason: op.Reason}
	err := tx.QueryRow(ctx, `SELECT a.tenant, a.project, a.environment, a.name, d.id, d.image, d.rollback_to
		FROM deployments d JOIN applications a ON a.box = d.box WHERE d.operation = $1`, op.ID).
		Scan(&e.Tenant, &e.Project, &e.Environment, &e.Application, &e.Deployment, &e.Image, &e.RollbackTo)
	if err != nil {
		return err
	}
	kind := DeploymentSucceeded
	if op.State == operation.Failed {
		kind = DeploymentFailed
	}
	return webhook.Record(ctx, tx, kind, e)
}

const (
	// almostFull is the percentage at which the website is told, and roomAgain
	// the one below which it can be told again. They differ, so that a volume
	// that stays around 85% does not make an event every minute.
	almostFull = 85
	roomAgain  = 80
)

// WatchVolumes looks every minute for volumes that are almost full, until ctx
// ends.
func WatchVolumes(ctx context.Context, db *pgxpool.Pool, log *slog.Logger, cluster *link.Cluster) {
	for {
		if err := CheckVolumes(ctx, db, cluster); err != nil && ctx.Err() == nil {
			log.Warn("cannot check how full the volumes are", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}

// CheckVolumes records an event for each volume that became almost full since
// the last time. Several replicas can do this at once.
func CheckVolumes(ctx context.Context, db *pgxpool.Pool, cluster *link.Cluster) error {
	rows, err := db.Query(ctx, "SELECT DISTINCT tenant FROM databases")
	if err != nil {
		return err
	}
	tenants, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	var errs []error
	for _, name := range tenants {
		// The platform still has to connect some. The start of the program logs them.
		if err := checkVolumes(ctx, db, cluster, name); err != nil && !errors.Is(err, link.ErrNotConnected) {
			errs = append(errs, fmt.Errorf("tenant %s: %w", name, err))
			// The others would only wait for it too.
			if transport := (*sdk.TransportError)(nil); errors.As(err, &transport) {
				break
			}
		}
	}
	return errors.Join(errs...)
}

func checkVolumes(ctx context.Context, db *pgxpool.Pool, cluster *link.Cluster, name string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	tenant, err := cluster.Tenant(ctx, db, name)
	if err != nil {
		return err
	}
	volumes, err := tenant.ListVolumes(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, v := range volumes {
		if v.Usage == nil || v.Usage.UsedBytes == nil {
			continue // not known
		}
		used, limit := *v.Usage.UsedBytes, uint64(max(v.SizeBytes, 0))
		if v.Usage.LimitBytes != nil {
			limit = *v.Usage.LimitBytes
		}
		if limit == 0 {
			continue
		}
		var err error
		switch percent := float64(used) / float64(limit) * 100; {
		case percent >= almostFull:
			err = warn(ctx, db, v.Name, used, limit)
		case percent < roomAgain:
			_, err = db.Exec(ctx, "UPDATE databases SET volume_warned = false WHERE box = $1 AND volume_warned", v.Name)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// warn records the event, unless that was done or the volume is not one of a
// database.
func warn(ctx context.Context, db *pgxpool.Pool, volume string, used, limit uint64) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		e := volumeEvent{UsedBytes: used, LimitBytes: limit}
		err := tx.QueryRow(ctx, `UPDATE databases SET volume_warned = true WHERE box = $1 AND NOT volume_warned AND NOT deleting
			RETURNING tenant, project, environment, name`, volume).Scan(&e.Tenant, &e.Project, &e.Environment, &e.Database)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return webhook.Record(ctx, tx, VolumeAlmostFull, e)
	})
}
