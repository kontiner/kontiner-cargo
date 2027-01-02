package application

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/savana-id/kontiner/sdk"

	"github.com/kontiner/kontiner-cargo/internal/link"
	"github.com/kontiner/kontiner-cargo/internal/operation"
)

const (
	deployKind = "application.deploy"
	deleteKind = "application.delete"

	databaseKind       = "database.apply"
	databaseDeleteKind = "database.delete"
)

type deployInput struct {
	Deployment string `json:"deployment"`
	// Need is nil in an operation of an older version.
	Need *need `json:"need,omitempty"`
}

type databaseInput struct {
	Box      string `json:"box"`
	Manifest string `json:"manifest"`
	Need     *need  `json:"need,omitempty"`
}

type deleteInput struct {
	Box string `json:"box"`
}

// rollout is the progress of both kinds: the operation in Kontiner.
type rollout struct {
	Operation string `json:"operation"`
}

// pause is the time between two looks at a rollout.
const pause = 2 * time.Second

// Handlers does the work of applications. preparePull is called with the Box of
// an application before each rollout, so that it can pull its image. It is nil
// without a registry.
func Handlers(db *pgxpool.Pool, log *slog.Logger, cluster *link.Cluster, preparePull func(context.Context, string) error) map[string]operation.Handler {
	return handlers(db, log, cluster, preparePull, pause)
}

func handlers(db *pgxpool.Pool, log *slog.Logger, cluster *link.Cluster, preparePull func(context.Context, string) error, pause time.Duration) map[string]operation.Handler {
	h := handler{db, log, cluster, preparePull, pause}
	return map[string]operation.Handler{
		deployKind: connected(h.deploy), deleteKind: h.delete, databaseKind: connected(h.applyDatabase), databaseDeleteKind: h.deleteDatabase}
}

// connected ends an operation that began when the tenant was connected, such as
// to another cluster. A delete is tried again instead, so that nothing is
// forgotten that still runs.
func connected(run operation.Handler) operation.Handler {
	return func(ctx context.Context, op operation.Operation) (operation.Step, error) {
		step, err := run(ctx, op)
		if errors.Is(err, link.ErrNotConnected) {
			return operation.Fail("The platform has not connected this tenant to the cluster. Try again after that."), nil
		}
		return step, err
	}
}

type handler struct {
	db          *pgxpool.Pool
	log         *slog.Logger
	cluster     *link.Cluster
	preparePull func(context.Context, string) error
	pause       time.Duration
}

func (h handler) deploy(ctx context.Context, op operation.Operation) (operation.Step, error) {
	var in deployInput
	if err := json.Unmarshal(op.Input, &in); err != nil {
		return operation.Step{}, err
	}
	manifest, box := "", ""
	if err := h.db.QueryRow(ctx, "SELECT manifest, box FROM deployments WHERE id = $1", in.Deployment).Scan(&manifest, &box); err != nil {
		return operation.Step{}, err
	}
	if op.Progress == nil {
		if h.preparePull != nil {
			if err := h.preparePull(ctx, box); err != nil {
				return operation.Step{}, err
			}
		}
	}
	return h.apply(ctx, op, box, manifest, in.Need, func() error {
		// The next deployment tries it again, so this one did not fail.
		if err := h.clean(ctx, op.Tenant, in.Deployment); err != nil {
			h.log.Warn("cannot delete unused Secrets", "operation", op.ID, "error", err)
		}
		return nil
	})
}

func (h handler) applyDatabase(ctx context.Context, op operation.Operation) (operation.Step, error) {
	var in databaseInput
	if err := json.Unmarshal(op.Input, &in); err != nil {
		return operation.Step{}, err
	}
	return h.apply(ctx, op, in.Box, in.Manifest, in.Need, func() error { return h.connect(ctx, in.Box) })
}

// apply rolls out a manifest in the first step, and looks how it goes in the
// others. After it succeeded it calls then, which can be called again.
func (h handler) apply(ctx context.Context, op operation.Operation, box, manifest string, needs *need, then func() error) (operation.Step, error) {
	tenant, err := h.cluster.Tenant(ctx, h.db, op.Tenant)
	if err != nil {
		return operation.Step{}, err
	}
	if op.Progress == nil {
		if needs != nil {
			err := limitBox(ctx, tenant, box, *needs)
			if refused, why := invalid(err); refused {
				return operation.Fail("Kontiner refused it: " + why), nil
			}
			if e := (*sdk.APIError)(nil); errors.Is(err, sdk.ErrConflict) && errors.As(err, &e) {
				return operation.Fail("Kontiner refused it: " + e.Message), nil // over the quota
			}
			if err != nil {
				return operation.Step{}, err
			}
		}
		r, err := tenant.Apply(ctx, []byte(manifest), sdk.ApplyOptions{IdempotencyKey: op.ID})
		if refused, why := invalid(err); refused {
			return operation.Fail("Kontiner refused it: " + why), nil
		}
		if err != nil {
			return operation.Step{}, err
		}
		return operation.Again(h.pause, rollout{r.OperationID}), nil
	}
	r, err := h.look(ctx, op)
	if err != nil {
		return operation.Step{}, err
	}
	switch r.Phase {
	case sdk.PhaseSucceeded:
		if needs != nil {
			// The limit is only too high if this fails, and the next one tries again.
			if err := limitBox(ctx, tenant, box, *needs); err != nil {
				h.log.Warn("cannot lower the limit of a Box", "operation", op.ID, "error", err)
			}
		}
		return operation.Done(), then()
	case sdk.PhaseFailed:
		return operation.Fail("The rollout failed: " + r.Reason), nil
	case sdk.PhaseAborted:
		return operation.Fail("The operator stopped the rollout: " + r.Reason), nil
	}
	return operation.Again(h.pause, nil), nil
}

func (h handler) delete(ctx context.Context, op operation.Operation) (operation.Step, error) {
	return h.deleteBox(ctx, op, func(ctx context.Context, tx pgx.Tx, box string) error {
		if _, err := tx.Exec(ctx, "DELETE FROM deployments WHERE box = $1", box); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `WITH gone AS (DELETE FROM applications WHERE box = $1 RETURNING box, tenant, project, environment, name, volume_gib)
			INSERT INTO left_volumes (volume, tenant, project, environment, database, application)
			SELECT box, tenant, project, environment, name, true FROM gone WHERE volume_gib > 0`, box)
		return err
	})
}

func (h handler) deleteDatabase(ctx context.Context, op operation.Operation) (operation.Step, error) {
	return h.deleteBox(ctx, op, func(ctx context.Context, tx pgx.Tx, box string) error {
		_, err := tx.Exec(ctx, `WITH gone AS (DELETE FROM databases WHERE box = $1 RETURNING box, tenant, project, environment, name)
			INSERT INTO left_volumes (volume, tenant, project, environment, database) SELECT * FROM gone`, box)
		return err
	})
}

// deleteBox deletes a Box with its Secrets, and then what forget deletes here.
func (h handler) deleteBox(ctx context.Context, op operation.Operation, forget func(context.Context, pgx.Tx, string) error) (operation.Step, error) {
	var in deleteInput
	if err := json.Unmarshal(op.Input, &in); err != nil {
		return operation.Step{}, err
	}
	tenant, err := h.cluster.Tenant(ctx, h.db, op.Tenant)
	if err != nil {
		return operation.Step{}, err
	}
	if op.Progress == nil {
		r, err := tenant.DeleteBox(ctx, in.Box, sdk.ActionOptions{IdempotencyKey: op.ID})
		if err == nil {
			return operation.Again(h.pause, rollout{r.OperationID}), nil
		}
		if !errors.Is(err, sdk.ErrNotFound) { // else it was never deployed
			return operation.Step{}, err
		}
	} else {
		r, err := h.look(ctx, op)
		if err != nil {
			return operation.Step{}, err
		}
		if !sdk.Terminal(r.Phase) {
			return operation.Again(h.pause, nil), nil
		}
		if r.Phase != sdk.PhaseSucceeded {
			// It stays, marked as being deleted, so that nobody thinks it is
			// gone while it can still run.
			return operation.Step{}, errors.New("delete of Box " + in.Box + ": " + r.Phase + ": " + r.Reason)
		}
	}
	if err := deleteSecrets(ctx, tenant, in.Box); err != nil {
		return operation.Step{}, err
	}
	// Kontiner keeps the limit too.
	if _, err := tenant.SetBoxLimits(ctx, in.Box, sdk.BoxLimitsChange{CPU: new(""), Memory: new(""), Storage: new("")}); err != nil {
		return operation.Step{}, err
	}
	return operation.Done(), pgx.BeginFunc(ctx, h.db, func(tx pgx.Tx) error { return forget(ctx, tx, in.Box) })
}

func (h handler) look(ctx context.Context, op operation.Operation) (*sdk.Result, error) {
	var p rollout
	if err := json.Unmarshal(op.Progress, &p); err != nil {
		return nil, err
	}
	tenant, err := h.cluster.Tenant(ctx, h.db, op.Tenant)
	if err != nil {
		return nil, err
	}
	return tenant.OperationResult(ctx, p.Operation)
}

// invalid reports whether Kontiner will never accept the manifest, such as
// because of a limit, and why.
func invalid(err error) (bool, string) {
	var e *sdk.APIError
	if !errors.Is(err, sdk.ErrInvalid) || !errors.As(err, &e) {
		return false, ""
	}
	return true, strings.Join(append([]string{e.Message}, e.Problems...), "; ")
}

// Instance is one running copy of an application.
type Instance struct {
	ID       string `json:"id"`
	Phase    string `json:"phase"`
	Ready    bool   `json:"ready"`
	Stopping bool   `json:"stopping,omitempty"`
	Reason   string `json:"reason,omitempty"`
	// What it used at the last report of its worker, which is seconds ago. Nil
	// when that is not known, which is not the same as 0.
	CPUMillis   *int    `json:"cpuMillis,omitempty"`
	MemoryBytes *uint64 `json:"memoryBytes,omitempty"`
	// ReceivedBytes and SentBytes count from its start. StorageBytes is towards
	// its storageMiB.
	ReceivedBytes *uint64 `json:"receivedBytes,omitempty"`
	SentBytes     *uint64 `json:"sentBytes,omitempty"`
	StorageBytes  *uint64 `json:"storageBytes,omitempty"`
}

// Status is what runs now.
type Status struct {
	Ready     int        `json:"ready"`
	Instances []Instance `json:"instances"`
}

// GetStatus asks Kontiner what runs of an application. It leaves out the
// nodes, which are not the customer's business.
func GetStatus(ctx context.Context, db *pgxpool.Pool, cluster *link.Cluster, e Environment, name string) (Status, error) {
	a, err := find(ctx, db, e, name, "")
	if err != nil {
		return Status{}, err
	}
	s := Status{Instances: []Instance{}}
	tenant, err := cluster.Tenant(ctx, db, e.Tenant)
	if err != nil {
		return s, err
	}
	b, err := tenant.GetBox(ctx, a.box)
	if errors.Is(err, sdk.ErrNotFound) {
		return s, nil // not deployed yet, or deleted
	}
	if err != nil {
		return s, err
	}
	for _, i := range b.Instances {
		if i.Ready && !i.Stopping {
			s.Ready++
		}
		out := Instance{ID: i.ID, Phase: i.Phase, Ready: i.Ready, Stopping: i.Stopping, Reason: i.Reason}
		if u := i.Usage; u != nil {
			out.MemoryBytes, out.ReceivedBytes, out.SentBytes, out.StorageBytes = u.MemoryBytes, u.ReceivedBytes, u.SentBytes, u.StorageBytes
			if u.CPUCores != nil {
				out.CPUMillis = new(int(math.Round(*u.CPUCores * 1000)))
			}
		}
		s.Instances = append(s.Instances, out)
	}
	return s, nil
}
