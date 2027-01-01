package kontinertest

import (
	"bytes"
	"context"
	"maps"
	"net/http"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/savana-id/kontiner/sdk"
)

// amount reads a quantity such as 500m, 512Mi, or 10Gi. CPU is in thousandths.
func amount(s string, cpu bool) int64 {
	unit := int64(1)
	if cpu {
		unit = 1000
	}
	for suffix, n := range map[string]int64{"m": 1, "Mi": 1 << 20, "Gi": 1 << 30} {
		if rest, ok := strings.CutSuffix(s, suffix); ok {
			s, unit = rest, n
		}
	}
	n, _ := strconv.ParseInt(s, 10, 64)
	return n * unit
}

// needs returns what the instances of a manifest use at their limits, and the
// sizes of its volumes. It wants every limit to be set.
func needs(manifest []byte) (q sdk.TenantQuota, sizes map[string]int64) {
	q.Boxes, sizes = 1, map[string]int64{}
	for d := yaml.NewDecoder(bytes.NewReader(manifest)); ; {
		var doc struct {
			Kind string
			Spec struct {
				Members   []struct{ Kind, Name, Size string }
				Replicas  int64
				Resources struct {
					Limits struct{ CPU, Memory, Storage string }
				}
			}
		}
		if d.Decode(&doc) != nil {
			return q, sizes
		}
		for _, m := range doc.Spec.Members {
			if m.Size != "" {
				sizes[m.Name] = amount(m.Size, false)
			}
		}
		if n, l := doc.Spec.Replicas, doc.Spec.Resources.Limits; doc.Kind == "Workload" {
			q.Instances += n
			q.CPUMillis += n * amount(l.CPU, true)
			q.MemBytes += n * amount(l.Memory, false)
			q.StorageBytes += n * amount(l.Storage, false)
		}
	}
}

// used is what the tenant uses if a Box has this manifest, or none if that is nil.
func (f *Fake) used(name string, manifest []byte) sdk.TenantQuota {
	var sum sdk.TenantQuota
	sizes := maps.Clone(f.sizes)
	add := func(m []byte) {
		q, s := needs(m)
		maps.Copy(sizes, s)
		sum.CPUMillis += q.CPUMillis
		sum.MemBytes += q.MemBytes
		sum.StorageBytes += q.StorageBytes
		sum.Boxes += q.Boxes
		sum.Instances += q.Instances
	}
	for n, b := range f.boxes {
		if n != name {
			add([]byte(b.manifest))
		}
	}
	if manifest != nil {
		add(manifest)
	}
	for _, n := range sizes {
		sum.StorageBytes += n
	}
	for _, r := range f.operations {
		if !sdk.Terminal(r.result.Phase) {
			sum.Operations++
		}
	}
	return sum
}

// room refuses a manifest that goes over the quota, or the limit of its Box.
func (f *Fake) room(name string, manifest []byte) error {
	old := f.used("", nil)
	next := f.used(name, manifest)
	q := f.quota
	for what, n := range map[string][3]int64{"cpu": {q.CPUMillis, old.CPUMillis, next.CPUMillis}, "memory": {q.MemBytes, old.MemBytes, next.MemBytes},
		"storage": {q.StorageBytes, old.StorageBytes, next.StorageBytes}, "boxes": {q.Boxes, old.Boxes, next.Boxes}, "instances": {q.Instances, old.Instances, next.Instances}} {
		if n[0] > 0 && n[2] > n[0] && n[2] > n[1] {
			return apiError(http.StatusBadRequest, "invalid", "tenant quota exceeded: "+what)
		}
	}
	had, need, l := f.boxNeeds(name, nil), f.boxNeeds(name, manifest), f.limits[name]
	if over(l.CPU, true, need.CPUMillis, had.CPUMillis) || over(l.Memory, false, need.MemBytes, had.MemBytes) || over(l.Storage, false, need.StorageBytes, had.StorageBytes) {
		return apiError(http.StatusBadRequest, "invalid", "Box "+name+" is over its limit")
	}
	return nil
}

func over(limit string, cpu bool, need, had int64) bool {
	return limit != "" && need > amount(limit, cpu) && need > had
}

// boxNeeds is for the manifest, or for the one that the Box has.
func (f *Fake) boxNeeds(name string, manifest []byte) sdk.TenantQuota {
	if manifest == nil {
		b := f.boxes[name]
		if b == nil {
			return sdk.TenantQuota{}
		}
		manifest = []byte(b.manifest)
	}
	q, sizes := needs(manifest)
	for _, n := range sizes {
		q.StorageBytes += n
	}
	return q
}

// TenantUsage is part of kontiner.Tenant.
func (f *Fake) TenantUsage(context.Context) (*sdk.TenantStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	if !f.made {
		return nil, notFound("tenant")
	}
	return &sdk.TenantStatus{Quota: f.quota, Used: f.used("", nil)}, nil
}

// SetTenantQuota is part of kontiner.Tenant.
func (f *Fake) SetTenantQuota(ctx context.Context, q sdk.TenantQuota) (*sdk.TenantStatus, error) {
	f.mu.Lock()
	if f.err != nil {
		defer f.mu.Unlock()
		return nil, f.err
	}
	f.made, f.quota = true, q
	f.mu.Unlock()
	return f.TenantUsage(ctx)
}

func (f *Fake) limitsOf(box string) *sdk.BoxLimitsStatus {
	l, n := f.limits[box], f.boxNeeds(box, nil)
	l.Needed.CPUMillis, l.Needed.MemBytes, l.Needed.StorageBytes = n.CPUMillis, n.MemBytes, n.StorageBytes
	return &l
}

// GetBoxLimits is part of kontiner.Tenant.
func (f *Fake) GetBoxLimits(_ context.Context, box string) (*sdk.BoxLimitsStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.limitsOf(box), f.err
}

// SetBoxLimits is part of kontiner.Tenant.
func (f *Fake) SetBoxLimits(_ context.Context, box string, ch sdk.BoxLimitsChange) (*sdk.BoxLimitsStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	l := *f.limitsOf(box)
	for _, v := range []struct {
		to, from   *string
		cpu        bool
		most, need int64
	}{{&l.CPU, ch.CPU, true, f.quota.CPUMillis, l.Needed.CPUMillis}, {&l.Memory, ch.Memory, false, f.quota.MemBytes, l.Needed.MemBytes},
		{&l.Storage, ch.Storage, false, f.quota.StorageBytes, l.Needed.StorageBytes}} {
		if v.from != nil {
			*v.to = *v.from
		}
		if n := amount(*v.to, v.cpu); *v.to != "" && (v.most > 0 && n > v.most || n < v.need) {
			return nil, conflict("over the limit of the Box")
		}
	}
	f.limits[box] = l
	return &l, nil
}
