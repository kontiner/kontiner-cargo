package application

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/savana-id/kontiner/sdk"

	"github.com/savana-id/kontiner-cargo/internal/kontiner"
	"github.com/savana-id/kontiner-cargo/internal/operation"
)

const (
	deployKind = "application.deploy"
	deleteKind = "application.delete"
)

type deployInput struct {
	Deployment string `json:"deployment"`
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

// Handlers does the work of applications.
func Handlers(db *pgxpool.Pool, cluster kontiner.Cluster) map[string]operation.Handler {
	return handlers(db, cluster, pause)
}

func handlers(db *pgxpool.Pool, cluster kontiner.Cluster, pause time.Duration) map[string]operation.Handler {
	h := handler{db, cluster, pause}
	return map[string]operation.Handler{deployKind: h.deploy, deleteKind: h.delete}
}

type handler struct {
	db      *pgxpool.Pool
	cluster kontiner.Cluster
	pause   time.Duration
}

func (h handler) deploy(ctx context.Context, op operation.Operation) (operation.Step, error) {
	if op.Progress == nil {
		var in deployInput
		if err := json.Unmarshal(op.Input, &in); err != nil {
			return operation.Step{}, err
		}
		var manifest string
		if err := h.db.QueryRow(ctx, "SELECT manifest FROM deployments WHERE id = $1", in.Deployment).Scan(&manifest); err != nil {
			return operation.Step{}, err
		}
		r, err := h.cluster.Apply(ctx, []byte(manifest), sdk.ApplyOptions{IdempotencyKey: op.ID})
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
		return operation.Done(), nil
	case sdk.PhaseFailed:
		return operation.Fail("The rollout failed: " + r.Reason), nil
	case sdk.PhaseAborted:
		return operation.Fail("The operator stopped the rollout: " + r.Reason), nil
	}
	return operation.Again(h.pause, nil), nil
}

func (h handler) delete(ctx context.Context, op operation.Operation) (operation.Step, error) {
	var in deleteInput
	if err := json.Unmarshal(op.Input, &in); err != nil {
		return operation.Step{}, err
	}
	if op.Progress == nil {
		r, err := h.cluster.DeleteBox(ctx, in.Box, sdk.ActionOptions{IdempotencyKey: op.ID})
		if errors.Is(err, sdk.ErrNotFound) { // it was never deployed
			return operation.Done(), h.forget(ctx, in.Box)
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
	if !sdk.Terminal(r.Phase) {
		return operation.Again(h.pause, nil), nil
	}
	if r.Phase != sdk.PhaseSucceeded {
		// The application stays, marked as being deleted, so that nobody
		// thinks it is gone while it can still run.
		return operation.Step{}, errors.New("delete of Box " + in.Box + ": " + r.Phase + ": " + r.Reason)
	}
	return operation.Done(), h.forget(ctx, in.Box)
}

func (h handler) look(ctx context.Context, op operation.Operation) (*sdk.Result, error) {
	var p rollout
	if err := json.Unmarshal(op.Progress, &p); err != nil {
		return nil, err
	}
	return h.cluster.OperationResult(ctx, p.Operation)
}

// forget removes an application whose Box is gone.
func (h handler) forget(ctx context.Context, box string) error {
	return pgx.BeginFunc(ctx, h.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM deployments WHERE box = $1", box); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "DELETE FROM applications WHERE box = $1", box)
		return err
	})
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
}

// Status is what runs now.
type Status struct {
	Ready     int        `json:"ready"`
	Instances []Instance `json:"instances"`
}

// GetStatus asks Kontiner what runs of an application. It leaves out the
// nodes, which are not the customer's business.
func GetStatus(ctx context.Context, db *pgxpool.Pool, cluster kontiner.Cluster, e Environment, name string) (Status, error) {
	a, err := find(ctx, db, e, name, "")
	if err != nil {
		return Status{}, err
	}
	s := Status{Instances: []Instance{}}
	b, err := cluster.GetBox(ctx, a.box)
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
		s.Instances = append(s.Instances, Instance{i.ID, i.Phase, i.Ready, i.Stopping, i.Reason})
	}
	return s, nil
}
