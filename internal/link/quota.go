package link

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner/sdk"

	"github.com/savana-id/kontiner-cargo/internal/database"
	"github.com/savana-id/kontiner-cargo/internal/input"
)

// Amounts are what the Boxes of a tenant may use together, at their limits and
// with all replicas.
type Amounts struct {
	CPUMillis  int64 `json:"cpuMillis"`
	MemoryMiB  int64 `json:"memoryMiB"`
	StorageMiB int64 `json:"storageMiB"` // volumes, also those that are left, and the files of instances
	Boxes      int64 `json:"boxes"`      // each application and each database is one
	Instances  int64 `json:"instances"`
}

// Limit is a number, or nil for no limit.
type Limit struct {
	N   *int64
	set bool
}

// UnmarshalJSON is also called for null, but not if the field is missing.
func (l *Limit) UnmarshalJSON(b []byte) error {
	l.set = true
	return json.Unmarshal(b, &l.N)
}

// MarshalJSON writes null for no limit.
func (l Limit) MarshalJSON() ([]byte, error) { return json.Marshal(l.N) }

// Limits is the quota of a tenant.
type Limits struct {
	CPUMillis  Limit `json:"cpuMillis"`
	MemoryMiB  Limit `json:"memoryMiB"`
	StorageMiB Limit `json:"storageMiB"`
	Boxes      Limit `json:"boxes"`
	Instances  Limit `json:"instances"`
}

// mostLimit keeps the number of bytes far from an overflow.
const mostLimit = 1_000_000_000

// quota is what Kontiner gets. It takes 0 for no limit, so 0 is refused here:
// whoever sends it wants the opposite.
func (l Limits) quota() (sdk.TenantQuota, error) {
	var q sdk.TenantQuota
	for _, v := range []struct {
		name string
		from Limit
		to   *int64
		unit int64
	}{{"cpuMillis", l.CPUMillis, &q.CPUMillis, 1}, {"memoryMiB", l.MemoryMiB, &q.MemBytes, 1 << 20}, {"storageMiB", l.StorageMiB, &q.StorageBytes, 1 << 20},
		{"boxes", l.Boxes, &q.Boxes, 1}, {"instances", l.Instances, &q.Instances, 1}} {
		if !v.from.set {
			return q, input.Error(v.name + " is missing in the quota; send null for no limit")
		}
		if v.from.N == nil {
			continue
		}
		if *v.from.N < 1 || *v.from.N > mostLimit {
			return q, input.Error(fmt.Sprintf("%s must be from 1 to %d, or null for no limit", v.name, mostLimit))
		}
		*v.to = *v.from.N * v.unit
	}
	return q, nil
}

// Quota says what a tenant may use, and what it does.
type Quota struct {
	Limits Limits  `json:"limits"`
	Used   Amounts `json:"used"`
	// Left is 0 for what is over the limit, after that was lowered.
	Left Limits `json:"left"`
}

func newQuota(s *sdk.TenantStatus) Quota {
	limit := func(n, unit int64) Limit {
		if n == 0 {
			return Limit{}
		}
		n /= unit
		return Limit{N: &n}
	}
	q, u := s.Quota, s.Used
	const mib = 1 << 20
	left := func(limit, used Limit) Limit {
		if limit.N == nil {
			return Limit{}
		}
		n := max(0, *limit.N-*used.N)
		return Limit{N: &n}
	}
	up := func(n int64) int64 { return (n + mib - 1) / mib }
	out := Quota{
		Limits: Limits{limit(q.CPUMillis, 1), limit(q.MemBytes, mib), limit(q.StorageBytes, mib), limit(q.Boxes, 1), limit(q.Instances, 1)},
		Used:   Amounts{u.CPUMillis, up(u.MemBytes), up(u.StorageBytes), u.Boxes, u.Instances},
	}
	l, n := out.Limits, out.Used
	out.Left = Limits{left(l.CPUMillis, Limit{N: &n.CPUMillis}), left(l.MemoryMiB, Limit{N: &n.MemoryMiB}), left(l.StorageMiB, Limit{N: &n.StorageMiB}),
		left(l.Boxes, Limit{N: &n.Boxes}), left(l.Instances, Limit{N: &n.Instances})}
	return out
}

// Quota returns the quota of a connected tenant.
func (c *Cluster) Quota(ctx context.Context, db database.DB, tenant string) (Quota, error) {
	t, err := c.Tenant(ctx, db, tenant)
	if err != nil {
		return Quota{}, err
	}
	s, err := t.TenantUsage(ctx)
	if err != nil {
		return Quota{}, err
	}
	return newQuota(s), nil
}

// SetQuota replaces the quota of a connected tenant. A lower one stops nothing
// that runs.
func (c *Cluster) SetQuota(ctx context.Context, tx pgx.Tx, tenant string, l Limits) (Quota, error) {
	q, err := l.quota()
	if err != nil {
		return Quota{}, err
	}
	if err := lock(ctx, tx, tenant); err != nil {
		return Quota{}, err
	}
	t, err := c.Tenant(ctx, tx, tenant)
	if err != nil {
		return Quota{}, err
	}
	now, err := t.TenantUsage(ctx)
	if err != nil {
		return Quota{}, err
	}
	q.Operations = now.Quota.Operations // the API does not have it, so it stays
	s, err := t.SetTenantQuota(ctx, q)
	if err != nil {
		return Quota{}, err
	}
	return newQuota(s), nil
}
