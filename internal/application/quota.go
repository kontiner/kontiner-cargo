package application

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner/sdk"

	"github.com/kontiner/kontiner-cargo/internal/database"
	"github.com/kontiner/kontiner-cargo/internal/kontiner"
	"github.com/kontiner/kontiner-cargo/internal/link"
)

// OverQuota means that a change does not fit in the quota of the tenant. The
// text says what is missing.
type OverQuota string

func (e OverQuota) Error() string { return string(e) }

// need is the most that a Box uses, as Kontiner counts it: with the limits of
// all replicas, but not the extra ones of a rollout.
type need struct {
	CPUMillis  int64 `json:"cpuMillis"`
	MemoryMiB  int64 `json:"memoryMiB"`
	StorageMiB int64 `json:"storageMiB"`
	Instances  int64 `json:"instances"`
}

func (s Settings) need() need {
	n := int64(s.Replicas)
	return need{int64(s.CPUMillis) * n, int64(s.MemoryMiB) * n, int64(s.StorageMiB)*n + int64(s.VolumeGiB)*1024, n}
}

// databaseFilesMiB is for the files of a database outside its volume.
const databaseFilesMiB = 1024

func (s DatabaseSettings) need() need {
	return need{int64(s.CPUMillis), int64(s.MemoryMiB), int64(s.StorageGiB)*1024 + databaseFilesMiB, 1}
}

const mib = 1 << 20

// fits returns OverQuota if the tenant has no room for a Box that needs next.
// What the Box has already counts for it, so that it can always become smaller.
// Kontiner checks again when the Box is rolled out: another change can take the
// room until then. Without a cluster there is no quota.
func fits(ctx context.Context, db database.DB, cluster *link.Cluster, name, box string, next need) error {
	if cluster == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tenant, err := cluster.Tenant(ctx, db, name)
	if errors.Is(err, link.ErrNotConnected) {
		return nil
	}
	if err != nil {
		return err
	}
	all, err := tenant.TenantUsage(ctx)
	if err != nil {
		return err
	}
	var had need
	boxes := int64(0)
	if b, err := tenant.GetBox(ctx, box); err == nil {
		boxes = 1
		for _, w := range b.Workloads {
			had.Instances += int64(w.Replicas)
		}
		now, err := tenant.GetBoxLimits(ctx, box)
		if err != nil {
			return err
		}
		had.CPUMillis, had.MemoryMiB, had.StorageMiB = now.Needed.CPUMillis, now.Needed.MemBytes/mib, now.Needed.StorageBytes/mib
	} else if !errors.Is(err, sdk.ErrNotFound) {
		return err
	}
	var over []string
	check := func(what, unit string, limit, used, had, next int64) {
		if limit > 0 && next > had && used-had+next > limit {
			over = append(over, fmt.Sprintf("%d%s of %s, and %d%s is left", next, unit, what, max(0, limit-used+had), unit))
		}
	}
	q, u := all.Quota, all.Used
	check("CPU", "m", q.CPUMillis, u.CPUMillis, had.CPUMillis, next.CPUMillis)
	check("memory", " MiB", q.MemBytes/mib, u.MemBytes/mib, had.MemoryMiB, next.MemoryMiB)
	check("storage", " MiB", q.StorageBytes/mib, u.StorageBytes/mib, had.StorageMiB, next.StorageMiB)
	check("the instances", "", q.Instances, u.Instances, had.Instances, next.Instances)
	check("the applications and databases", "", q.Boxes, u.Boxes, boxes, 1)
	if len(over) > 0 {
		return OverQuota("This does not fit in the quota of the tenant. It needs " + strings.Join(over, "; ") + ".")
	}
	return nil
}

// limitBox sets the limit of a Box to what it needs, so that Kontiner holds it
// to that whoever applies a manifest. Call it before a rollout, and again after
// it: until then, the limit has room for the revision that runs.
func limitBox(ctx context.Context, tenant kontiner.Tenant, box string, next need) error {
	now, err := tenant.GetBoxLimits(ctx, box)
	if err != nil {
		return err
	}
	cpu := fmt.Sprintf("%dm", max(next.CPUMillis, now.Needed.CPUMillis))
	memory := fmt.Sprintf("%dMi", max(next.MemoryMiB, now.Needed.MemBytes/mib))
	storage := fmt.Sprintf("%dMi", max(next.StorageMiB, now.Needed.StorageBytes/mib))
	if now.CPU == cpu && now.Memory == memory && now.Storage == storage {
		return nil
	}
	_, err = tenant.SetBoxLimits(ctx, box, sdk.BoxLimitsChange{CPU: &cpu, Memory: &memory, Storage: &storage})
	return err
}

// Volume is where a database, or an application from a template, keeps its data.
type Volume struct {
	Name string `json:"name"`
	// Without these, the volume was not made by Kontiner Cargo.
	Project     string `json:"project,omitempty"`
	Environment string `json:"environment,omitempty"`
	Database    string `json:"database,omitempty"`
	Application string `json:"application,omitempty"`
	// Deleted is true if the database or application is gone. The volume still counts.
	Deleted bool  `json:"deleted"`
	SizeMiB int64 `json:"sizeMiB"`
	// UsedMiB is nil if it is not known.
	UsedMiB *int64 `json:"usedMiB,omitempty"`
}

// Volumes returns the volumes of a tenant, by name.
func Volumes(ctx context.Context, db database.DB, cluster *link.Cluster, name string) ([]Volume, error) {
	tenant, err := cluster.Tenant(ctx, db, name)
	if err != nil {
		return nil, err
	}
	list, err := tenant.ListVolumes(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, `SELECT box, project, environment, name, '', false FROM databases WHERE tenant = $1
		UNION ALL SELECT box, project, environment, '', name, false FROM applications WHERE tenant = $1 AND volume_gib > 0
		UNION ALL SELECT volume, project, environment, CASE WHEN application THEN '' ELSE database END, CASE WHEN application THEN database ELSE '' END, true
			FROM left_volumes WHERE tenant = $1`, name)
	if err != nil {
		return nil, err
	}
	known := map[string]Volume{}
	var v Volume
	if _, err := pgx.ForEachRow(rows, []any{&v.Name, &v.Project, &v.Environment, &v.Database, &v.Application, &v.Deleted}, func() error {
		known[v.Name] = v
		return nil
	}); err != nil {
		return nil, err
	}
	out := make([]Volume, len(list))
	for i, v := range list {
		out[i] = known[v.Name]
		out[i].Name = v.Name
		used, size := usage(v)
		out[i].SizeMiB = int64(size / mib)
		if used != nil {
			n := int64((*used + mib - 1) / mib)
			out[i].UsedMiB = &n
		}
	}
	return out, nil
}

// usage returns how much is in a volume, or nil if that is not known, and how
// much can be, or 0 if there is no limit.
func usage(v sdk.Volume) (used *uint64, size uint64) {
	size = uint64(max(v.SizeBytes, 0))
	if v.Usage == nil {
		return nil, size
	}
	if v.Usage.LimitBytes != nil {
		size = *v.Usage.LimitBytes
	}
	return v.Usage.UsedBytes, size
}
