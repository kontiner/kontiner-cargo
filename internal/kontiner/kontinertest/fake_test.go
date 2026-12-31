package kontinertest

import (
	"context"
	"errors"
	"testing"

	"github.com/savana-id/kontiner/sdk"

	"github.com/savana-id/kontiner-cargo/internal/kontiner"
)

var _ kontiner.Cluster = (*Cluster)(nil)

func TestFake(t *testing.T) { Contract(t, NewCluster(), "shop", "example.com/web:1") }

func TestFakeHoldsAndFails(t *testing.T) {
	ctx := context.Background()
	f := New()
	f.Hold()
	box := func(name string) []byte { return []byte("kind: Box\nmetadata: {name: " + name + "}\n") }
	r, err := f.Apply(ctx, box("shop"), sdk.ApplyOptions{})
	if err != nil || r.Phase != sdk.PhaseRunning {
		t.Fatalf("got %+v, %v", r, err)
	}
	if _, err := f.Apply(ctx, box("shop"), sdk.ApplyOptions{}); !errors.Is(err, sdk.ErrConflict) {
		t.Errorf("second operation on the Box: %v", err)
	}
	if _, err := f.Apply(ctx, box("other"), sdk.ApplyOptions{}); err != nil {
		t.Errorf("another Box: %v", err)
	}
	f.Finish(r.OperationID, sdk.PhaseFailed, "not ready")
	if r, err := f.OperationResult(ctx, r.OperationID); err != nil || r.Phase != sdk.PhaseFailed || r.Reason != "not ready" {
		t.Errorf("got %+v, %v", r, err)
	}
	down := &sdk.TransportError{Err: errors.New("no route")}
	f.Fail(down)
	if _, err := f.GetBox(ctx, "shop"); err != error(down) {
		t.Errorf("got %v", err)
	}
	f.Fail(nil)
	if _, err := f.GetBox(ctx, "shop"); err != nil {
		t.Error(err)
	}
}
