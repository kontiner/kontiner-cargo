package harbortest

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
)

// Use says how many bytes the images of a project have.
func (f *Fake) Use(project string, bytes int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.used[project] = bytes
}

// QuotaOf returns the storage quota of a project.
func (f *Fake) QuotaOf(project string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.quotaOf(project)
}

func (f *Fake) quotaOf(project string) int64 { return cmp.Or(f.quotas[project], f.quota) }

// The IDs of a project and of its quota differ.
const (
	firstProject = 10
	firstQuota   = 500
)

func (f *Fake) getProject(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := slices.Index(f.projects, r.PathValue("name"))
	if i < 0 {
		fail(w, 404, "no such project")
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"project_id": firstProject + i, "name": f.projects[i]})
}

func (f *Fake) listQuotas(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.RefuseQuotas {
		fail(w, 403, "forbidden")
		return
	}
	list := []any{}
	for i, name := range f.projects {
		if q := r.URL.Query(); f.WrongQuotas && i == len(f.projects)-1 || !f.WrongQuotas && f.quota != 0 && (q.Get("reference") == "" || q.Get("reference") == "project") &&
			(q.Get("reference_id") == "" || q.Get("reference_id") == strconv.Itoa(firstProject+i)) {
			list = append(list, map[string]any{"id": firstQuota + i, "ref": map[string]any{"id": firstProject + i, "name": name},
				"hard": map[string]int64{"storage": f.quotaOf(name)}, "used": map[string]int64{"storage": f.used[name]}})
		}
	}
	_ = json.NewEncoder(w).Encode(list)
}

func (f *Fake) setQuota(w http.ResponseWriter, r *http.Request) {
	var in struct{ Hard map[string]int64 }
	_ = json.NewDecoder(r.Body).Decode(&in)
	id, _ := strconv.Atoi(r.PathValue("id"))
	i := id - firstQuota
	f.mu.Lock()
	defer f.mu.Unlock()
	bytes := in.Hard["storage"]
	switch {
	case i < 0 || i >= len(f.projects):
		fail(w, 404, fmt.Sprintf("quota %d not found", id))
	case len(in.Hard) != 1 || bytes < -1 || bytes == 0:
		fail(w, 400, "invalid quota")
	case !f.IgnoreQuotas:
		f.quotas[f.projects[i]] = bytes
	}
}
