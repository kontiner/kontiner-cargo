// Package kontinertest has a Kontiner cluster for tests that exists only in
// memory.
package kontinertest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/savana-id/kontiner/sdk"

	"github.com/savana-id/kontiner-cargo/internal/kontiner"
)

// Cluster has a Fake for each tenant.
type Cluster struct {
	mu      sync.Mutex
	id      string
	tenants map[string]*Fake
}

// NewCluster returns a cluster without tenants.
func NewCluster() *Cluster { return &Cluster{id: "sha256:test", tenants: map[string]*Fake{}} }

// ID is part of kontiner.Cluster.
func (c *Cluster) ID() string { return c.id }

// Another returns an empty cluster with another ID.
func (c *Cluster) Another() *Cluster { n := NewCluster(); n.id = c.id + "-2"; return n }

// Of returns what is in a tenant, which does not have to be made yet.
func (c *Cluster) Of(name string) *Fake {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tenants[name] == nil {
		c.tenants[name] = New()
		c.tenants[name].made = false
	}
	return c.tenants[name]
}

// Tenant is part of kontiner.Cluster.
func (c *Cluster) Tenant(name string) (kontiner.Tenant, error) {
	if name == "" || name == "default" || len(name) > 32 || strings.Contains(name, "--") {
		return nil, sdk.ErrInvalid
	}
	return c.Of(name), nil
}

// CreateTenant is part of kontiner.Cluster.
func (c *Cluster) CreateTenant(_ context.Context, name string, quota sdk.TenantQuota) error {
	if _, err := c.Tenant(name); err != nil {
		return err
	}
	f := c.Of(name)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if f.made {
		return kontiner.ErrTenantExists
	}
	f.made, f.quota = true, quota
	return nil
}

// Fake acts as the API of a cluster for one tenant, as far as Contract checks.
// It does not validate manifests as Kontiner does.
type Fake struct {
	mu   sync.Mutex
	made bool
	// sizes are those of the volumes, which stay when a Box is deleted.
	quota  sdk.TenantQuota
	sizes  map[string]int64
	limits map[string]sdk.BoxLimitsStatus
	// hold keeps new operations running until Finish.
	hold       bool
	err        error
	boxes      map[string]*box
	revisions  map[string]int64 // the last of each Box, also after a delete
	operations map[string]*request
	keys       map[string]*request                     // by idempotency key
	secrets    map[string]map[string]map[string][]byte // by Box and name
	logs       map[string]*sdk.Logs                    // by Box
	volumes    []sdk.Volume
}

type box struct {
	manifest string
	box      sdk.Box
}

type request struct {
	what   string // what was asked for, to compare with a repeated key
	result sdk.Result
}

// New returns an empty tenant, in which every operation succeeds at once.
func New() *Fake {
	return &Fake{made: true, boxes: map[string]*box{}, revisions: map[string]int64{}, operations: map[string]*request{}, keys: map[string]*request{},
		secrets: map[string]map[string]map[string][]byte{}, sizes: map[string]int64{}, limits: map[string]sdk.BoxLimitsStatus{}, logs: map[string]*sdk.Logs{}}
}

// Hold makes new operations run until Finish ends them.
func (f *Fake) Hold() { f.mu.Lock(); defer f.mu.Unlock(); f.hold = true }

// Release ends Hold. The operations that run succeed.
func (f *Fake) Release() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hold = false
	for _, r := range f.operations {
		if !sdk.Terminal(r.result.Phase) {
			r.result.Phase = sdk.PhaseSucceeded
		}
	}
}

// Fail makes every call return err, such as an *sdk.TransportError, until it
// is called with nil.
func (f *Fake) Fail(err error) { f.mu.Lock(); defer f.mu.Unlock(); f.err = err }

// Finish ends an operation, such as with sdk.PhaseFailed and a reason.
func (f *Fake) Finish(operation, phase, reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.operations[operation]
	r.result.Phase, r.result.Reason = phase, reason
}

// SetInstances says what runs in a Box.
func (f *Fake) SetInstances(name string, instances ...sdk.Instance) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.boxes[name].box.Instances = instances
}

// SetVolumes says which volumes there are. A manifest makes none here.
func (f *Fake) SetVolumes(volumes ...sdk.Volume) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.volumes = volumes
}

// ListVolumes is part of kontiner.Tenant.
func (f *Fake) ListVolumes(context.Context) ([]sdk.Volume, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.volumes), f.err
}

// Made reports whether Kontiner has the tenant.
func (f *Fake) Made() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.made }

// Boxes returns the names of the Boxes, sorted.
func (f *Fake) Boxes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(maps.Keys(f.boxes))
}

// Manifest returns the last manifest applied to a Box, or "".
func (f *Fake) Manifest(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b := f.boxes[name]; b != nil {
		return b.manifest
	}
	return ""
}

func apiError(status int, code, message string) error {
	return &sdk.APIError{Status: status, Code: code, Message: message}
}

func notFound(what string) error {
	return apiError(http.StatusNotFound, "not_found", what+" not found")
}

func conflict(message string) error { return apiError(http.StatusConflict, "conflict", message) }

// parse reads as much of a manifest as GetBox returns.
func parse(manifest []byte) (sdk.Box, error) {
	var b sdk.Box
	d := yaml.NewDecoder(bytes.NewReader(manifest))
	for {
		var doc struct {
			Kind     string
			Metadata struct{ Name string }
			Spec     struct {
				Members  []sdk.BoxMember
				Image    string
				Replicas int
			}
		}
		err := d.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return b, apiError(http.StatusBadRequest, "invalid", err.Error())
		}
		switch doc.Kind {
		case "Box":
			b.Name, b.Members = doc.Metadata.Name, doc.Spec.Members
		case "Workload":
			b.Workloads = append(b.Workloads, sdk.Workload{Name: doc.Metadata.Name, Image: doc.Spec.Image, Replicas: doc.Spec.Replicas})
		}
	}
	if b.Name == "" {
		return b, apiError(http.StatusBadRequest, "invalid", "the manifest has no Box")
	}
	for i := range b.Workloads {
		b.Workloads[i].Box = b.Name
	}
	return b, nil
}

// begin returns the operation of a repeated key, or makes a new one. done
// reports the first.
func (f *Fake) begin(name, key, what string) (r *request, done bool, err error) {
	if key == "" {
		key = sdk.NewIdempotencyKey()
	}
	if r := f.keys[key]; r != nil {
		if r.what != what {
			return nil, false, conflict("the idempotency key was used for another request")
		}
		return r, true, nil
	}
	for id, r := range f.operations {
		if r.result.Box == name && !sdk.Terminal(r.result.Phase) {
			return nil, false, conflict("operation " + id + " is in progress for Box " + name)
		}
	}
	r = &request{what: what, result: sdk.Result{OperationID: fmt.Sprintf("op-%d", len(f.operations)+1), Box: name, Phase: sdk.PhaseSucceeded, IdempotencyKey: key}}
	if f.hold {
		r.result.Phase = sdk.PhaseRunning
	}
	f.operations[r.result.OperationID], f.keys[key] = r, r
	return r, false, nil
}

// Apply is part of kontiner.Tenant.
func (f *Fake) Apply(_ context.Context, manifest []byte, o sdk.ApplyOptions) (*sdk.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	if !f.made {
		return nil, sdk.ErrNotFound
	}
	b, err := parse(manifest)
	if err != nil {
		return nil, err
	}
	if o.DryRun {
		return &sdk.Result{Box: b.Name}, nil
	}
	now := f.boxes[b.Name]
	if _, repeated := f.keys[o.IdempotencyKey]; !repeated &&
		(o.IfNew && now != nil || o.IfRevision != 0 && (now == nil || now.box.Revision != o.IfRevision)) {
		return nil, apiError(http.StatusPreconditionFailed, "conflict", "Box "+b.Name+" has another revision")
	}
	if f.keys[o.IdempotencyKey] == nil {
		if err := f.room(b.Name, manifest); err != nil {
			return nil, err
		}
	}
	r, done, err := f.begin(b.Name, o.IdempotencyKey, "apply "+string(manifest))
	if err != nil {
		return nil, err
	}
	out := r.result
	if done {
		return &out, nil
	}
	_, sizes := needs(manifest)
	maps.Copy(f.sizes, sizes)
	if now == nil || now.manifest != string(manifest) {
		f.revisions[b.Name]++
		out.Changed = true
	}
	b.Revision = f.revisions[b.Name]
	f.boxes[b.Name] = &box{string(manifest), b}
	out.Revision, r.result.Revision = b.Revision, b.Revision
	return &out, nil
}

// OperationResult is part of kontiner.Tenant.
func (f *Fake) OperationResult(_ context.Context, id string) (*sdk.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	r := f.operations[id]
	if r == nil {
		return nil, notFound("operation " + id)
	}
	out := r.result
	return &out, nil
}

// GetBox is part of kontiner.Tenant.
func (f *Fake) GetBox(_ context.Context, name string) (*sdk.Box, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	b := f.boxes[name]
	if b == nil {
		return nil, notFound("box " + name)
	}
	out := b.box
	return &out, nil
}

// DeleteBox is part of kontiner.Tenant.
func (f *Fake) DeleteBox(_ context.Context, name string, o sdk.ActionOptions) (*sdk.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	now := f.boxes[name]
	if _, repeated := f.keys[o.IdempotencyKey]; !repeated {
		if now == nil {
			return nil, notFound("box " + name)
		}
		if o.IfRevision != 0 && o.IfRevision != now.box.Revision {
			return nil, apiError(http.StatusPreconditionFailed, "conflict", "Box "+name+" has another revision")
		}
	}
	r, done, err := f.begin(name, o.IdempotencyKey, fmt.Sprintf("delete %s at %d", name, o.IfRevision))
	if err != nil {
		return nil, err
	}
	if !done {
		delete(f.boxes, name)
	}
	out := r.result
	return &out, nil
}

// PutSecret is part of kontiner.Tenant. It starts no rollout.
func (f *Fake) PutSecret(_ context.Context, box, name string, u sdk.SecretUpdate) (sdk.SecretMetadata, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return sdk.SecretMetadata{}, f.err
	}
	if !f.made {
		return sdk.SecretMetadata{}, sdk.ErrNotFound
	}
	if len(u.Values) == 0 {
		return sdk.SecretMetadata{}, apiError(http.StatusBadRequest, "invalid", "invalid Secret keys or source version")
	}
	if f.secrets[box] == nil {
		f.secrets[box] = map[string]map[string][]byte{}
	}
	f.secrets[box][name] = maps.Clone(u.Values)
	return sdk.SecretMetadata{Name: name, Keys: slices.Sorted(maps.Keys(u.Values))}, nil
}

// ListSecrets is part of kontiner.Tenant.
func (f *Fake) ListSecrets(_ context.Context, box string) ([]sdk.SecretMetadata, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	var list []sdk.SecretMetadata
	for _, name := range slices.Sorted(maps.Keys(f.secrets[box])) {
		list = append(list, sdk.SecretMetadata{Name: name, Keys: slices.Sorted(maps.Keys(f.secrets[box][name]))})
	}
	return list, nil
}

// DeleteSecret is part of kontiner.Tenant.
func (f *Fake) DeleteSecret(_ context.Context, box, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	delete(f.secrets[box], name)
	return nil
}

// Secret returns the values of a Secret, or nil if there is none.
func (f *Fake) Secret(box, name string) map[string][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.secrets[box][name])
}

// Log adds a line to the log of an instance of a Box, which can exist only
// here.
func (f *Fake) Log(box, instance string, at time.Time, stream, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	l := f.logsOf(box, instance)
	at = at.UTC().Truncate(time.Millisecond)
	l.Lines = append(l.Lines, sdk.LogLine{Instance: instance, Node: "node-of-" + instance, Time: at, Stream: stream, Text: text})
}

// LogError makes the log of an instance unreadable, or readable again.
func (f *Fake) LogError(box, instance string, unreadable bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	l := f.logsOf(box, instance)
	l.Errors = slices.DeleteFunc(l.Errors, func(e sdk.LogError) bool { return e.Instance == instance })
	if unreadable {
		l.Errors = append(l.Errors, sdk.LogError{Instance: instance, Message: "worker node-of-" + instance + " is not reporting"})
	}
}

func (f *Fake) logsOf(box, instance string) *sdk.Logs {
	if f.logs[box] == nil {
		f.logs[box] = &sdk.Logs{}
	}
	if l := f.logs[box]; !slices.Contains(l.Instances, instance) {
		l.Instances = append(l.Instances, instance)
	}
	return f.logs[box]
}

// Logs is part of kontiner.Tenant.
func (f *Fake) Logs(_ context.Context, o sdk.LogOptions) (*sdk.Logs, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	all := f.logs[o.Box]
	if all == nil {
		return nil, notFound("instances of box " + o.Box)
	}
	out := &sdk.Logs{Instances: slices.Clone(all.Instances), Errors: slices.Clone(all.Errors)}
	count := map[string]int{}
	for _, l := range slices.Backward(all.Lines) {
		unreadable := slices.ContainsFunc(all.Errors, func(e sdk.LogError) bool { return e.Instance == l.Instance })
		if unreadable || count[l.Instance] == o.Limit || o.Since != 0 && time.Since(l.Time) > o.Since {
			continue
		}
		count[l.Instance]++
		out.Lines = append(out.Lines, l)
	}
	slices.Reverse(out.Lines)
	slices.SortStableFunc(out.Lines, func(a, b sdk.LogLine) int { return a.Time.Compare(b.Time) })
	return out, nil
}
