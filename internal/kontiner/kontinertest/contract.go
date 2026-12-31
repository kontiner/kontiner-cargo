package kontinertest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/savana-id/kontiner/sdk"

	"github.com/savana-id/kontiner-cargo/internal/kontiner"
)

// Contract checks what Kontiner Cargo relies on. It runs against Cluster in
// every test, and can run against a real one, so that the two stay the same.
// The tenants red and blue must not exist. It makes a Box with this name in red.
func Contract(t *testing.T, cluster kontiner.Cluster, name, image string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	tenant := func(name string) kontiner.Tenant {
		t.Helper()
		c, err := cluster.Tenant(name)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	for _, name := range []string{"", "default", "a--b", strings.Repeat("a", 33)} {
		if _, err := cluster.Tenant(name); !errors.Is(err, sdk.ErrInvalid) {
			t.Errorf("tenant %q: %v", name, err)
		}
	}
	c := tenant("red")
	run := sdk.NewIdempotencyKey() // so that the keys are new on a real cluster
	manifest := func(replicas string) []byte {
		return []byte(strings.NewReplacer("NAME", name, "IMAGE", image, "REPLICAS", replicas).Replace(`apiVersion: kontiner.io/v1alpha1
kind: Box
metadata: {name: NAME}
spec: {members: [{kind: Workload, name: web}]}
---
apiVersion: kontiner.io/v1alpha1
kind: Workload
metadata: {name: web}
spec:
  image: IMAGE
  replicas: REPLICAS
  imagePullSecrets: [{ref: a}]
  resources: {requests: {cpu: 10m, memory: 16Mi}, limits: {memory: 32Mi}}
`))
	}
	wantErr := func(what string, err, want error) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Fatalf("%s: got %v, want %v", what, err, want)
		}
	}
	apply := func(replicas, key string, o sdk.ApplyOptions) *sdk.Result {
		t.Helper()
		o.IdempotencyKey = run + key
		r, err := c.Apply(ctx, manifest(replicas), o)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	finish := func(r *sdk.Result) {
		t.Helper()
		for {
			now, err := c.OperationResult(ctx, r.OperationID)
			if err != nil {
				t.Fatal(err)
			}
			if sdk.Terminal(now.Phase) {
				if now.Phase != sdk.PhaseSucceeded {
					t.Fatalf("%s: %s", now.Phase, now.Reason)
				}
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	_, err := c.Apply(ctx, manifest("1"), sdk.ApplyOptions{})
	wantErr("apply in a missing tenant", err, sdk.ErrNotFound)
	_, err = c.PutSecret(ctx, name, "a", sdk.SecretUpdate{Values: map[string][]byte{"KEY": []byte("x")}})
	wantErr("Secret in a missing tenant", err, sdk.ErrNotFound)
	if err := cluster.CreateTenant(ctx, "red"); err != nil {
		t.Fatal(err)
	}
	wantErr("make an empty tenant again", cluster.CreateTenant(ctx, "red"), kontiner.ErrTenantExists)

	_, err = c.GetBox(ctx, name)
	wantErr("get a missing Box", err, sdk.ErrNotFound)
	_, err = c.DeleteBox(ctx, name, sdk.ActionOptions{IdempotencyKey: run + "missing"})
	wantErr("delete a missing Box", err, sdk.ErrNotFound)
	_, err = c.OperationResult(ctx, "op-missing")
	wantErr("get a missing operation", err, sdk.ErrNotFound)
	_, err = c.Logs(ctx, sdk.LogOptions{Box: name})
	wantErr("logs of a missing Box", err, sdk.ErrNotFound)
	_, err = c.Apply(ctx, []byte("kind: Nothing\n"), sdk.ApplyOptions{})
	wantErr("apply nonsense", err, sdk.ErrInvalid)

	if list, err := c.ListVolumes(ctx); err != nil || len(list) != 0 {
		t.Fatalf("volumes of an empty tenant: %+v, %v", list, err)
	}
	if list, err := c.ListSecrets(ctx, name); err != nil || len(list) != 0 {
		t.Fatalf("Secrets of a missing Box: %+v, %v", list, err)
	}
	if err := c.DeleteSecret(ctx, name, "a"); err != nil {
		t.Fatal(err)
	}

	secrets := func(want ...string) {
		t.Helper()
		list, err := c.ListSecrets(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, s := range list {
			got = append(got, s.Name+"="+strings.Join(s.Keys, ","))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("Secrets: got %v, want %v", got, want)
		}
	}
	secrets()
	for _, s := range []string{"b", "a"} { // before the Box exists
		if _, err := c.PutSecret(ctx, name, s, sdk.SecretUpdate{Values: map[string][]byte{"KEY": []byte("value")}}); err != nil {
			t.Fatal(err)
		}
	}
	secrets("a=KEY", "b=KEY")
	_, err = c.PutSecret(ctx, name, "c", sdk.SecretUpdate{})
	wantErr("a Secret without values", err, sdk.ErrInvalid)

	first := apply("1", "a", sdk.ApplyOptions{IfNew: true})
	if first.OperationID == "" || first.Box != name || first.Revision < 1 || !first.Changed {
		t.Fatalf("first apply: %+v", first)
	}
	finish(first)
	b, err := c.GetBox(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if b.Revision != first.Revision || len(b.Workloads) != 1 || b.Workloads[0].Replicas != 1 || b.Workloads[0].Image != image {
		t.Fatalf("the Box: %+v", b)
	}

	// Another tenant has nothing of it, and can use the same names.
	wantErr("make a tenant that is in use", cluster.CreateTenant(ctx, "red"), kontiner.ErrTenantExists)
	if err := cluster.CreateTenant(ctx, "blue"); err != nil {
		t.Fatal(err)
	}
	blue := tenant("blue")
	_, err = blue.GetBox(ctx, name)
	wantErr("get a Box of another tenant", err, sdk.ErrNotFound)
	_, err = blue.OperationResult(ctx, first.OperationID)
	wantErr("get an operation of another tenant", err, sdk.ErrNotFound)
	_, err = blue.Logs(ctx, sdk.LogOptions{Box: name})
	wantErr("logs of another tenant", err, sdk.ErrNotFound)
	_, err = blue.DeleteBox(ctx, name, sdk.ActionOptions{IdempotencyKey: run + "blue"})
	wantErr("delete a Box of another tenant", err, sdk.ErrNotFound)
	if list, err := blue.ListSecrets(ctx, name); err != nil || len(list) != 0 {
		t.Fatalf("Secrets of another tenant: %+v, %v", list, err)
	}
	if err := blue.DeleteSecret(ctx, name, "a"); err != nil {
		t.Fatal(err)
	}
	secrets("a=KEY", "b=KEY")

	// A new account to pull changes nothing that runs: see the revisions below.
	if _, err := c.PutSecret(ctx, name, "a", sdk.SecretUpdate{Values: map[string][]byte{"KEY": []byte("new")}}); err != nil {
		t.Fatal(err)
	}

	if again := apply("1", "a", sdk.ApplyOptions{IfNew: true}); again.OperationID != first.OperationID {
		t.Fatalf("the same key made another operation: %+v", again)
	}
	_, err = c.Apply(ctx, manifest("2"), sdk.ApplyOptions{IdempotencyKey: run + "a"})
	wantErr("another manifest with the same key", err, sdk.ErrConflict)
	_, err = c.Apply(ctx, manifest("2"), sdk.ApplyOptions{IdempotencyKey: run + "b", IfNew: true})
	wantErr("apply to a Box that exists, only if it is new", err, sdk.ErrPrecondition)
	_, err = c.Apply(ctx, manifest("2"), sdk.ApplyOptions{IdempotencyKey: run + "c", IfRevision: first.Revision + 5})
	wantErr("apply at another revision", err, sdk.ErrPrecondition)

	same := apply("1", "d", sdk.ApplyOptions{})
	if same.OperationID == first.OperationID || same.Changed || same.Revision != first.Revision {
		t.Fatalf("the same manifest with a new key: %+v", same)
	}
	finish(same)
	second := apply("2", "e", sdk.ApplyOptions{IfRevision: first.Revision})
	if second.Revision != first.Revision+1 || !second.Changed {
		t.Fatalf("second apply: %+v", second)
	}
	finish(second)

	_, err = c.DeleteBox(ctx, name, sdk.ActionOptions{IdempotencyKey: run + "f", IfRevision: first.Revision})
	wantErr("delete at another revision", err, sdk.ErrPrecondition)
	del := func(key string) *sdk.Result {
		t.Helper()
		r, err := c.DeleteBox(ctx, name, sdk.ActionOptions{IdempotencyKey: run + key})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	gone := del("g")
	finish(gone)
	_, err = c.GetBox(ctx, name)
	wantErr("get a deleted Box", err, sdk.ErrNotFound)
	if again := del("g"); again.OperationID != gone.OperationID {
		t.Fatalf("the same key made another delete: %+v", again)
	}

	secrets("a=KEY", "b=KEY") // they stay
	for _, s := range []string{"a", "b", "missing"} {
		if err := c.DeleteSecret(ctx, name, s); err != nil {
			t.Fatal(err)
		}
	}
	secrets()

	back := apply("1", "h", sdk.ApplyOptions{IfNew: true})
	if back.Revision != second.Revision+1 {
		t.Fatalf("after a delete the revisions do not go on: %+v", back)
	}
	finish(back)
	finish(del("i"))
}
