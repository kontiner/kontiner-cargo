// Package kontiner connects to the API of a Kontiner cluster.
package kontiner

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/savana-id/kontiner/sdk"
)

// ErrTenantExists is the answer to CreateTenant if Kontiner has that tenant.
var ErrTenantExists = errors.New("Kontiner already has a tenant with this name")

// Cluster is a Kontiner with a tenant for each tenant of Kontiner Cargo. New
// makes one, and so does kontinertest.NewCluster.
type Cluster interface {
	// ID tells this cluster from others. It changes if the cluster gets
	// another CA.
	ID() string
	// Tenant returns what may be done in one tenant. There is no way to do it in
	// another, or in all. It fails only for a name that no tenant can have.
	Tenant(name string) (Tenant, error)
	// CreateTenant makes a tenant with a quota, in which zero is no limit. One
	// that is there stays as it is, also its quota, and the answer is
	// ErrTenantExists.
	CreateTenant(ctx context.Context, name string, quota sdk.TenantQuota) error
}

// Tenant is the part of the Kontiner API that Kontiner Cargo uses, for one
// tenant. All names are without the prefix that Kontiner gives them.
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
	// TenantUsage returns the quota, and what the Boxes use at their limits.
	// The volumes of deleted Boxes count too.
	TenantUsage(ctx context.Context) (*sdk.TenantStatus, error)
	// SetTenantQuota replaces the quota, in which zero is no limit. An Apply
	// that goes over it is sdk.ErrInvalid.
	SetTenantQuota(ctx context.Context, q sdk.TenantQuota) (*sdk.TenantStatus, error)
	// GetBoxLimits returns the limits of a Box, which does not have to exist,
	// and what it needs.
	GetBoxLimits(ctx context.Context, box string) (*sdk.BoxLimitsStatus, error)
	// SetBoxLimits refuses less than the Box needs, and more than the quota.
	SetBoxLimits(ctx context.Context, box string, ch sdk.BoxLimitsChange) (*sdk.BoxLimitsStatus, error)
}

// StoredPrefix is what Kontiner puts before the names of Boxes, volumes, and
// instances of a tenant. Only what does not come from its API has it, such as
// the logs in Loki.
func StoredPrefix(tenant string) string { return "ktn-" + tenant + "--" }

// MaxName is how long the name of a Box or volume of a tenant can be.
func MaxName(tenant string) int { return 63 - len(StoredPrefix(tenant)) }

type cluster struct {
	all *sdk.Client
	id  string
}

// New uses a client with the role Platform, and the ID of its cluster.
func New(c *sdk.Client, id string) Cluster { return cluster{c, id} }

func (c cluster) ID() string { return c.id }

func (c cluster) scoped(name string) (*sdk.Client, error) {
	t, err := c.all.ForTenant(name)
	if err != nil {
		return nil, fmt.Errorf("tenant %q in Kontiner: %w", name, err)
	}
	return t, nil
}

func (c cluster) Tenant(name string) (Tenant, error) {
	t, err := c.scoped(name)
	if err != nil {
		return nil, err
	}
	return t, nil
}

func (c cluster) CreateTenant(ctx context.Context, name string, quota sdk.TenantQuota) error {
	t, err := c.scoped(name)
	if err != nil {
		return err
	}
	// Kontiner has no way to make a tenant only if it is missing: K-20.
	_, err = t.TenantUsage(ctx)
	if errors.Is(err, sdk.ErrNotFound) {
		_, err = t.SetTenantQuota(ctx, quota)
		return err
	}
	if err == nil {
		return ErrTenantExists
	}
	return err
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

// ID returns the ID of the cluster whose ca.crt is in the directory: the
// SHA-256 of the first certificate in it, as Kontiner shows it.
func ID(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err != nil {
		return "", err
	}
	block, _ := pem.Decode(b)
	if block == nil || block.Type != "CERTIFICATE" {
		return "", fmt.Errorf("ca.crt in %s has no certificate", dir)
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(block.Bytes)), nil
}
