// Package harbortest has a Harbor for tests.
package harbortest

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"testing"
)

// User and Password are those that may make projects and robots.
const (
	User     = "robot$cargo"
	Password = "harbor-hunter2"
)

// Robot is an account that can push to a project.
type Robot struct {
	Name, Secret, Project string
	Push                  bool
}

// Fake has the checks that Harbor 2.15.0 has in its source. It was never
// compared with a real one.
type Fake struct {
	URL string

	mu       sync.Mutex
	projects []string
	robots   map[int64]Robot
	last     int64
	down     bool
	images   map[string][]artifact // by project/repository
	quota    int64
	quotas   map[string]int64 // of the projects with one of their own
	used     map[string]int64
	// IgnoreQuotas makes Harbor accept a quota and not use it, RefuseQuotas is
	// a robot that may not change them, and WrongQuotas makes a search find the
	// one of the last project.
	IgnoreQuotas, RefuseQuotas, WrongQuotas bool
	// Made, if set, is called after a robot was made, before the answer.
	Made func()
}

// The same for projects and robots.
var nameRE = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*$`)

// New starts a Harbor.
func New(t *testing.T) *Fake {
	f := &Fake{robots: map[int64]Robot{}, images: map[string][]artifact{}, quota: 5 << 30, quotas: map[string]int64{}, used: map[string]int64{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v2.0/projects", f.project)
	mux.HandleFunc("GET /api/v2.0/projects/{name}", f.getProject)
	mux.HandleFunc("GET /api/v2.0/projects/{name}/summary", f.summary)
	mux.HandleFunc("GET /api/v2.0/quotas", f.listQuotas)
	mux.HandleFunc("PUT /api/v2.0/quotas/{id}", f.setQuota)
	mux.HandleFunc("DELETE /api/v2.0/projects/{name}", f.deleteProject)
	mux.HandleFunc("GET /api/v2.0/projects/{name}/repositories", f.repositories)
	mux.HandleFunc("DELETE /api/v2.0/projects/{name}/repositories/{repository}", f.deleteRepository)
	mux.HandleFunc("GET /api/v2.0/projects/{name}/repositories/{repository}/artifacts", f.artifacts)
	mux.HandleFunc("DELETE /api/v2.0/projects/{name}/repositories/{repository}/artifacts/{digest}", f.deleteArtifact)
	mux.HandleFunc("POST /api/v2.0/robots", f.robot)
	mux.HandleFunc("DELETE /api/v2.0/robots/{id}", f.remove)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, _ := r.BasicAuth()
		f.mu.Lock()
		down := f.down
		f.mu.Unlock()
		switch {
		case down:
			fail(w, 500, "down")
		case user != User || password != Password:
			fail(w, 401, "unauthorized")
		default:
			mux.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(s.Close)
	f.URL = s.URL
	return f
}

// Down makes every request fail, until it is called with false.
func (f *Fake) Down(down bool) { f.mu.Lock(); defer f.mu.Unlock(); f.down = down }

// Quota sets the storage quota that projects get. -1 is no limit, and 0 is what
// Harbor answers when quotas are off.
func (f *Fake) Quota(bytes int64) { f.mu.Lock(); defer f.mu.Unlock(); f.quota = bytes }

func (f *Fake) summary(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case !slices.Contains(f.projects, r.PathValue("name")):
		fail(w, 404, "no such project")
	case f.quota == 0:
		_, _ = w.Write([]byte(`{"repo_count":0}`))
	default:
		name := r.PathValue("name")
		_, _ = fmt.Fprintf(w, `{"repo_count":0,"quota":{"hard":{"storage":%d},"used":{"storage":%d}}}`, f.quotaOf(name), f.used[name])
	}
}

// Robots returns the robots that there are.
func (f *Fake) Robots() (list []Robot) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.robots {
		list = append(list, r)
	}
	return list
}

// Projects returns the projects in the order in which they were made.
func (f *Fake) Projects() []string { f.mu.Lock(); defer f.mu.Unlock(); return slices.Clone(f.projects) }

func fail(w http.ResponseWriter, status int, message string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"errors": []any{map[string]string{"code": "X", "message": message}}})
}

func (f *Fake) project(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name     string `json:"project_name"`
		Metadata struct{ Public string }
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case !nameRE.MatchString(in.Name) || len(in.Name) > 255 || in.Metadata.Public != "false":
		fail(w, 400, "invalid project")
	case slices.Contains(f.projects, in.Name):
		fail(w, 409, "the project exists")
	default:
		f.projects = append(f.projects, in.Name)
		w.WriteHeader(201)
	}
}

// allowed has the days for what the robots of Kontiner Cargo can do.
var allowed = map[string]int{"[{repository push} {repository pull}]": 1, "[{repository pull}]": 90}

func (f *Fake) robot(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name, Level string
		Duration    int
		Permissions []struct {
			Kind, Namespace string
			Access          []struct{ Resource, Action string }
		}
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	if !nameRE.MatchString(in.Name) || in.Level != "project" || len(in.Permissions) != 1 || in.Permissions[0].Kind != "project" ||
		allowed[fmt.Sprint(in.Permissions[0].Access)] != in.Duration {
		fail(w, 400, "invalid robot")
		return
	}
	f.mu.Lock()
	project := in.Permissions[0].Namespace
	if !slices.Contains(f.projects, project) {
		f.mu.Unlock()
		fail(w, 404, "no such project")
		return
	}
	f.last++
	id := f.last
	bot := Robot{"robot$" + project + "+" + in.Name, rand.Text(), project, in.Duration == 1}
	f.robots[id] = bot
	made := f.Made
	f.mu.Unlock()
	if made != nil {
		made()
	}
	w.WriteHeader(201)
	_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "name": bot.Name, "secret": bot.Secret, "expires_at": 1})
}

func (f *Fake) remove(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.robots[id]; !ok {
		fail(w, 404, "robot not found")
		return
	}
	delete(f.robots, id)
}
