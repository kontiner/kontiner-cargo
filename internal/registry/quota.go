package registry

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/savana-id/kontiner-cargo/internal/database"
	"github.com/savana-id/kontiner-cargo/internal/input"
	"github.com/savana-id/kontiner-cargo/internal/store"
)

// ErrQuota means that Harbor did not confirm a new quota.
var ErrQuota = errors.New("cannot set the quota of the project")

const mib = 1 << 20

// Quota is how much disk the images of a tenant may use in Harbor, and how much
// they do. Layers that several images share count once.
type Quota struct {
	// LimitMiB and LeftMiB are nil without a limit. Builds are refused then.
	LimitMiB *int64 `json:"limitMiB,omitempty"`
	UsedMiB  int64  `json:"usedMiB"`
	LeftMiB  *int64 `json:"leftMiB,omitempty"`
}

type storage struct {
	Storage int64 `json:"storage"`
}

// storageOf returns the quota of a project in bytes, and what is used. The
// quota is -1 for no limit, and 0 if quotas are off in Harbor.
func (r *Registry) storageOf(ctx context.Context, project string) (hard, used int64, err error) {
	var out struct{ Quota struct{ Hard, Used storage } }
	_, err = r.call(ctx, http.MethodGet, "/projects/"+project+"/summary", nil, &out)
	return out.Quota.Hard.Storage, out.Quota.Used.Storage, err
}

func newQuota(hard, used int64) Quota {
	q := Quota{UsedMiB: (used + mib - 1) / mib}
	if hard > 0 {
		limit := hard / mib
		left := max(0, limit-q.UsedMiB)
		q.LimitMiB, q.LeftMiB = &limit, &left
	}
	return q
}

// Quota returns the quota of a tenant, or nil if it is not known: there is no
// registry, the tenant has no project yet, or Harbor does not answer soon. The
// rest of a quota can be shown without it.
func (r *Registry) Quota(ctx context.Context, tenant string) *Quota {
	if r == nil {
		return nil
	}
	known := false
	if err := r.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM harbor_projects WHERE name = $1)", Project(tenant)).Scan(&known); err != nil || !known {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	hard, used, err := r.storageOf(ctx, Project(tenant))
	if err != nil {
		r.log.Warn("cannot read the quota of a project", "tenant", tenant, "error", err)
		return nil
	}
	q := newQuota(hard, used)
	return &q
}

// SetQuota sets the quota of a tenant, and makes its project if there is none.
// A lower one deletes nothing, but refuses pushes. db must be a transaction.
func (r *Registry) SetQuota(ctx context.Context, db database.DB, tenant string, limitMiB int64) (Quota, error) {
	if limitMiB < 1 || limitMiB > 1_000_000_000 {
		return Quota{}, input.Error("limitMiB must be from 1 to 1000000000")
	}
	// One at a time, and not while the tenant is deleted.
	if _, err := store.One[struct{ Name string }](ctx, db, "SELECT name FROM tenants WHERE name = $1 FOR NO KEY UPDATE", tenant); err != nil {
		return Quota{}, err
	}
	name := Project(tenant)
	if err := r.makeProject(ctx, tenant); err != nil {
		return Quota{}, fmt.Errorf("%w: %w", ErrQuota, err)
	}
	if err := r.setStorage(ctx, name, limitMiB*mib); err != nil {
		return Quota{}, fmt.Errorf("%w %s: %w", ErrQuota, name, err)
	}
	hard, used, err := r.storageOf(ctx, name)
	if err == nil && hard != limitMiB*mib {
		err = fmt.Errorf("it still has %d bytes", hard)
	}
	if err != nil {
		return Quota{}, fmt.Errorf("%w %s: %w", ErrQuota, name, err)
	}
	return newQuota(hard, used), nil
}

func (r *Registry) setStorage(ctx context.Context, project string, bytes int64) error {
	var p struct {
		ID int64 `json:"project_id"`
	}
	if _, err := r.call(ctx, http.MethodGet, "/projects/"+project, nil, &p); err != nil {
		return err
	}
	var list []struct {
		ID  int64
		Ref struct{ Name string }
	}
	query := url.Values{"reference": {"project"}, "reference_id": {strconv.FormatInt(p.ID, 10)}}
	if _, err := r.call(ctx, http.MethodGet, "/quotas?"+query.Encode(), nil, &list); err != nil {
		return err
	}
	// The name too: a wrong one would change the quota of another customer.
	if p.ID == 0 || len(list) != 1 || list[0].Ref.Name != project {
		return fmt.Errorf("Harbor has %d quotas for it: are quotas turned on?", len(list))
	}
	_, err := r.call(ctx, http.MethodPut, "/quotas/"+strconv.FormatInt(list[0].ID, 10), map[string]storage{"hard": {bytes}}, nil)
	return err
}
