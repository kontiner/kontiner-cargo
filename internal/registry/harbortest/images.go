package harbortest

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

type artifact struct {
	Digest   string    `json:"digest"`
	PushTime time.Time `json:"push_time"`
	part     bool
}

// Push puts an image into a repository, such as cargo-acme/shop/web, and makes
// the project if there is none. If it is part of another image, it cannot be
// deleted alone.
func (f *Fake) Push(repository, digest string, at time.Time, part bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if project, _, _ := strings.Cut(repository, "/"); !slices.Contains(f.projects, project) {
		f.projects = append(f.projects, project)
	}
	f.images[repository] = append(f.images[repository], artifact{digest, at, part})
}

// Images returns the digests in a repository, sorted.
func (f *Fake) Images(repository string) (list []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.images[repository] {
		list = append(list, a.Digest)
	}
	slices.Sort(list)
	return list
}

func page[T any](w http.ResponseWriter, r *http.Request, all []T) {
	n, _ := strconv.Atoi(r.URL.Query().Get("page"))
	size, err := strconv.Atoi(r.URL.Query().Get("page_size"))
	if err != nil || size > 100 || n < 1 {
		fail(w, 422, "page_size")
		return
	}
	from := min((n-1)*size, len(all))
	_ = json.NewEncoder(w).Encode(all[from:min(from+size, len(all))])
}

func (f *Fake) repositories(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Contains(f.projects, r.PathValue("name")) {
		fail(w, 404, "no such project")
		return
	}
	var list []map[string]string
	for name := range f.images {
		if strings.HasPrefix(name, r.PathValue("name")+"/") {
			list = append(list, map[string]string{"name": name})
		}
	}
	slices.SortFunc(list, func(a, b map[string]string) int { return strings.Compare(a["name"], b["name"]) })
	page(w, r, list)
}

// repository returns the full name. In the path it is encoded twice, and the
// server has decoded it once.
func repository(r *http.Request) string {
	name, err := url.PathUnescape(r.PathValue("repository"))
	if err != nil || strings.Contains(r.PathValue("repository"), "/") {
		return ""
	}
	return r.PathValue("name") + "/" + name
}

func (f *Fake) artifacts(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	list, ok := f.images[repository(r)]
	if !ok {
		fail(w, 404, "no such repository")
		return
	}
	page(w, r, list)
}

func (f *Fake) deleteArtifact(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	list := f.images[repository(r)]
	i := slices.IndexFunc(list, func(a artifact) bool { return a.Digest == r.PathValue("digest") })
	switch {
	case i < 0:
		fail(w, 404, "no such artifact")
	case list[i].part:
		fail(w, 412, "the deleting artifact is referenced by others")
	default:
		f.images[repository(r)] = slices.Delete(slices.Clone(list), i, i+1)
	}
}

func (f *Fake) deleteRepository(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.images[repository(r)]; !ok {
		fail(w, 404, "no such repository")
		return
	}
	delete(f.images, repository(r))
}

func (f *Fake) deleteProject(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	project := r.PathValue("name")
	for name := range f.images {
		if strings.HasPrefix(name, project+"/") {
			fail(w, 412, "the project contains repositories, can not be deleted")
			return
		}
	}
	i := slices.Index(f.projects, project)
	if i < 0 {
		fail(w, 404, "no such project")
		return
	}
	f.projects = slices.Delete(slices.Clone(f.projects), i, i+1)
	for id, bot := range f.robots {
		if bot.Project == project {
			delete(f.robots, id)
		}
	}
}
