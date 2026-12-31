// Package kontiner connects to the API of a Kontiner cluster.
package kontiner

import (
	"context"
	"crypto/tls"
	"fmt"
	"path/filepath"

	"github.com/savana-id/kontiner/sdk"
)

// Cluster is the part of the Kontiner API that Kontiner Cargo uses. It is
// small on purpose: the certificate may do much more. *sdk.Client has these
// methods, and so does kontinertest.Fake.
type Cluster interface {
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
	// ListVolumes returns all volumes, with how full they are if that is known.
	ListVolumes(ctx context.Context) ([]sdk.Volume, error)
}

var _ Cluster = (*sdk.Client)(nil)

// Connect returns a client for the API at url. The directory holds ca.crt,
// tls.crt, and tls.key. The last two are read again for every new connection,
// so a certificate can be renewed while the program runs. Connect does not
// contact the cluster, but it fails if the files cannot be used.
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
