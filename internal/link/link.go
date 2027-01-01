// Package link knows which tenants of Kontiner belong to Kontiner Cargo. A
// tenant with the right name can be somebody else's, so only the platform can
// connect one, and nothing reaches one that is not connected.
package link

import (
	"context"
	"errors"
	"time"

	"github.com/savana-id/kontiner/sdk"

	"github.com/savana-id/kontiner-cargo/internal/database"
	"github.com/savana-id/kontiner-cargo/internal/input"
	"github.com/savana-id/kontiner-cargo/internal/kontiner"
	"github.com/savana-id/kontiner-cargo/internal/store"
)

// ErrNotConnected means that the platform has not connected the tenant to this
// cluster.
var ErrNotConnected = errors.New("the tenant is not connected to the cluster")

// Cluster gives access to the connected tenants of a cluster. It is the only
// way to the cluster for the rest of the program.
type Cluster struct{ all kontiner.Cluster }

// New uses a cluster.
func New(all kontiner.Cluster) *Cluster { return &Cluster{all} }

// Connection says whether a tenant is connected to the cluster in use.
type Connection struct {
	Connected bool `json:"connected"`
	// Existing is true if the tenant was in the cluster before.
	Existing    bool       `json:"existing"`
	ConnectedAt *time.Time `json:"connectedAt,omitempty"`
	Cluster     string     `json:"cluster"`
}

// Get returns the connection of a tenant.
func (c *Cluster) Get(ctx context.Context, db database.DB, tenant string) (Connection, error) {
	n, err := store.One[Connection](ctx, db, `SELECT true, existing, connected_at, cluster FROM cluster_tenants
		WHERE cluster = $1 AND tenant = $2`, c.all.ID(), tenant)
	if errors.Is(err, store.ErrNotFound) {
		return Connection{Cluster: c.all.ID()}, nil
	}
	return n, err
}

// Check returns ErrNotConnected if the tenant is not connected.
func (c *Cluster) Check(ctx context.Context, db database.DB, tenant string) error {
	n, err := c.Get(ctx, db, tenant)
	if err == nil && !n.Connected {
		err = ErrNotConnected
	}
	return err
}

// Tenant returns what may be done in a connected tenant. In a transaction, db
// must be that, so that it needs no second connection to the database.
func (c *Cluster) Tenant(ctx context.Context, db database.DB, tenant string) (kontiner.Tenant, error) {
	if err := c.Check(ctx, db, tenant); err != nil {
		return nil, err
	}
	return c.all.Tenant(tenant)
}

// lock lets one change at a time to the tenant in the cluster.
func lock(ctx context.Context, db database.DB, tenant string) error {
	_, err := store.One[struct{ Name string }](ctx, db, "SELECT name FROM tenants WHERE name = $1 FOR NO KEY UPDATE", tenant)
	return err
}

// Connect makes the tenant in the cluster and connects it. One that is already
// there gives kontiner.ErrTenantExists, unless useExisting says that it belongs
// to this tenant. It keeps its quota. To connect again changes nothing, except
// that a tenant which the cluster has lost is made again.
//
// A new one gets the quota, which can be nil for none.
//
// db must be a transaction. If that fails after the tenant was made, the next
// attempt finds an existing one: nobody can tell then whose it is.
func (c *Cluster) Connect(ctx context.Context, db database.DB, tenant string, useExisting bool, quota *Limits) (Connection, error) {
	var q sdk.TenantQuota
	if quota != nil {
		if useExisting {
			return Connection{}, input.Error("an existing tenant keeps its quota: send either quota or useExisting")
		}
		var err error
		if q, err = quota.quota(); err != nil {
			return Connection{}, err
		}
	}
	if err := lock(ctx, db, tenant); err != nil {
		return Connection{}, err
	}
	now, err := c.Get(ctx, db, tenant)
	if err != nil {
		return Connection{}, err
	}
	err = c.all.CreateTenant(ctx, tenant, q)
	existing := errors.Is(err, kontiner.ErrTenantExists)
	if err != nil && (!existing || !useExisting && !now.Connected) {
		return Connection{}, err
	}
	if now.Connected {
		return now, nil
	}
	if _, err := db.Exec(ctx, "INSERT INTO cluster_tenants (cluster, tenant, existing) VALUES ($1, $2, $3)", c.all.ID(), tenant, existing); err != nil {
		return Connection{}, err
	}
	return c.Get(ctx, db, tenant)
}

// Unconnected returns the tenants that the platform still has to connect.
func (c *Cluster) Unconnected(ctx context.Context, db database.DB) ([]string, error) {
	list, err := store.Many[struct{ Name string }](ctx, db, `SELECT name FROM tenants t
		WHERE NOT EXISTS (SELECT FROM cluster_tenants WHERE cluster = $1 AND tenant = t.name) ORDER BY name COLLATE "C"`, c.all.ID())
	names := make([]string, len(list))
	for i, t := range list {
		names[i] = t.Name
	}
	return names, err
}
