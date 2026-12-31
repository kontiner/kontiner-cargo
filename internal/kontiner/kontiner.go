// Package kontiner connects to the API of a Kontiner cluster.
package kontiner

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/savana-id/kontiner/sdk"
)

// ErrTenantInUse is the answer to CreateTenant if somebody else uses that
// tenant of Kontiner.
var ErrTenantInUse = errors.New("Kontiner has a tenant with this name that is in use")

// Cluster is a Kontiner with a tenant for each tenant of Kontiner Cargo. New
// makes one, and so does kontinertest.NewCluster.
type Cluster interface {
	// Tenant returns what may be done in one tenant. There is no way to do it in
	// another, or in all. It fails only for a name that no tenant can have.
	Tenant(name string) (Tenant, error)
	// CreateTenant makes a tenant without a quota. One that is there but empty
	// stays as it is.
	CreateTenant(ctx context.Context, name string) error
}

// Tenant is the part of the Kontiner API that Kontiner Cargo uses, for one
// tenant. All names are without the prefix that Kontiner gives them.
//
// A tenant can be missing in Kontiner, such as one from before the cluster was
// connected. Then nothing is in it, and it is made with the first Apply or
// PutSecret.
type Tenant interface {
	// Apply starts the rollout of a manifest. With the same idempotency key,
	// the same manifest starts nothing new.
	Apply(ctx context.Context, manifest []byte, o sdk.ApplyOptions) (*sdk.Result, error)
	// OperationResult says how far a rollout or delete is.
	OperationResult(ctx context.Context, id string) (*sdk.Result, error)
	GetBox(ctx context.Context, name string) (*sdk.Box, error)
	// DeleteBox keeps the volumes of the Box.
	DeleteBox(ctx context.Context, name string, o sdk.ActionOptions) (*sdk.Result, error)
	// PutSecret replaces the values of a Secret of a Box, which does not have to
	// exist yet. If the Box uses the Secret, this starts a rollout,
	// but not if it only pulls images with it.
	PutSecret(ctx context.Context, box, name string, u sdk.SecretUpdate) (sdk.SecretMetadata, error)
	// ListSecrets returns the Secrets of a Box without their values. They stay
	// when the Box is deleted.
	ListSecrets(ctx context.Context, box string) ([]sdk.SecretMetadata, error)
	// DeleteSecret is no error if there is no such Secret.
	DeleteSecret(ctx context.Context, box, name string) error
	// Logs returns recent lines of the instances of a Box, or sdk.ErrNotFound
	// if it has none.
	Logs(ctx context.Context, o sdk.LogOptions) (*sdk.Logs, error)
	// ListVolumes returns the volumes, with how full they are if that is known.
	ListVolumes(ctx context.Context) ([]sdk.Volume, error)
}

// StoredPrefix is what Kontiner puts before the names of Boxes, volumes, and
// instances of a tenant. Only what does not come from its API has it, such as
// the logs in Loki.
func StoredPrefix(tenant string) string { return "ktn-" + tenant + "--" }

// MaxName is how long the name of a Box or volume of a tenant can be.
func MaxName(tenant string) int { return 63 - len(StoredPrefix(tenant)) }

type cluster struct{ all *sdk.Client }

// New uses a client with the role Platform.
func New(c *sdk.Client) Cluster { return cluster{c} }

func (c cluster) scoped(name string) (scoped, error) {
	t, err := c.all.ForTenant(name)
	if err != nil {
		return scoped{}, fmt.Errorf("tenant %q in Kontiner: %w", name, err)
	}
	return scoped{t}, nil
}

func (c cluster) Tenant(name string) (Tenant, error) { return c.scoped(name) }

func (c cluster) CreateTenant(ctx context.Context, name string) error {
	t, err := c.scoped(name)
	if err != nil {
		return err
	}
	now, err := t.TenantUsage(ctx)
	if errors.Is(err, sdk.ErrNotFound) {
		return t.create(ctx)
	}
	if err == nil && now.Used != (sdk.TenantQuota{}) {
		return ErrTenantInUse
	}
	return err
}

// scoped is a client for one tenant that also works while that is missing.
type scoped struct{ *sdk.Client }

func (t scoped) create(ctx context.Context) error {
	_, err := t.SetTenantQuota(ctx, sdk.TenantQuota{}) // zero is no limit
	return err
}

// orCreate does something again after it made the tenant, if that was missing.
func (t scoped) orCreate(ctx context.Context, do func() error) error {
	err := do()
	if !errors.Is(err, sdk.ErrNotFound) {
		return err
	}
	// Something else can be missing. A tenant that exists has a quota, which
	// create would replace.
	if _, now := t.TenantUsage(ctx); !errors.Is(now, sdk.ErrNotFound) {
		return errors.Join(err, now)
	}
	if err := t.create(ctx); err != nil {
		return err
	}
	return do()
}

func (t scoped) Apply(ctx context.Context, manifest []byte, o sdk.ApplyOptions) (r *sdk.Result, err error) {
	err = t.orCreate(ctx, func() (err error) { r, err = t.Client.Apply(ctx, manifest, o); return err })
	return r, err
}

func (t scoped) PutSecret(ctx context.Context, box, name string, u sdk.SecretUpdate) (m sdk.SecretMetadata, err error) {
	err = t.orCreate(ctx, func() (err error) { m, err = t.Client.PutSecret(ctx, box, name, u); return err })
	return m, err
}

// Connect returns a client for the API at url. The directory holds ca.crt,
// tls.crt, and tls.key. The last two are read again for every new connection,
// so a certificate can be renewed while the program runs. Connect does not
// contact the cluster, but it fails if the files cannot be used. The
// certificate needs the role Platform.
func Connect(url, dir string) (*sdk.Client, error) {
	cfg, err := sdk.InClusterTLS(dir)
	if err != nil {
		return nil, fmt.Errorf("certificates in %s: %w", dir, err)
	}
	if _, err := tls.LoadX509KeyPair(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")); err != nil {
		return nil, fmt.Errorf("certificates in %s: %w", dir, err)
	}
	return sdk.New(sdk.Config{Server: url, TLSConfig: cfg, UserAgent: "kontiner-cargo"})
}
