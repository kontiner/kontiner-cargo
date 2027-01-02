package githubtest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// Pull is a pull request.
type Pull struct {
	Repository, Head, Base, Title, Body string
	Number                              int
	Open                                bool
}

// Address is where the customer sees it.
func (p Pull) Address() string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", p.Repository, p.Number)
}

// NoPulls makes installations not have the permission for pull requests, as
// those from before the App asked for it.
func (f *Fake) NoPulls(on bool) { f.mu.Lock(); defer f.mu.Unlock(); f.noPulls = on }

// Pulls returns all pull requests, the oldest first.
func (f *Fake) Pulls() []Pull { f.mu.Lock(); defer f.mu.Unlock(); return append([]Pull{}, f.pulls...) }

// ClosePull merges the newest pull request or not, and returns the event of it.
func (f *Fake) ClosePull(merge bool) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := &f.pulls[len(f.pulls)-1]
	p.Open = false
	if merge {
		f.copyFiles(p.Repository, p.Head, p.Base)
	}
	return fmt.Sprintf(`{"action":"closed","pull_request":{"html_url":%q,"merged":%t},"repository":{"id":%d}}`, p.Address(), merge, f.picked[p.Repository].id)
}

func (f *Fake) copyFiles(repository, from, to string) {
	for k, v := range f.files {
		if path, ok := strings.CutPrefix(k, repository+"@"+from+"/"); ok {
			f.files[repository+"@"+to+"/"+path] = v
		}
	}
}

func (f *Fake) hasBranch(repository, branch string) bool {
	return branch == "main" || branch == "release/1.0" || f.branches[repository+"@"+branch]
}

// mayWrite says for which repository a request is, if its token may change it.
func (f *Fake) mayWrite(w http.ResponseWriter, r *http.Request, pulls bool) (string, bool) {
	name := r.PathValue("owner") + "/" + r.PathValue("repo")
	token := r.Header.Get("Authorization")
	if !strings.HasSuffix(token, "_"+strconv.FormatInt(f.picked[name].id, 10)) || pulls && !strings.HasPrefix(token, "Bearer ghs_pulls-") {
		reply(w, 403, map[string]string{"message": "Resource not accessible by integration"})
		return "", false
	}
	return name, true
}

func (f *Fake) makeBranch(w http.ResponseWriter, r *http.Request) {
	name, ok := f.mayWrite(w, r, false)
	if !ok {
		return
	}
	var in struct{ Ref, Sha string }
	_ = json.NewDecoder(r.Body).Decode(&in)
	branch, ok := strings.CutPrefix(in.Ref, "refs/heads/")
	if !ok || in.Sha != f.head || f.hasBranch(name, branch) {
		reply(w, 422, map[string]string{"message": "Reference already exists"})
		return
	}
	f.resetBranch(name, branch)
	reply(w, 201, map[string]string{"ref": in.Ref})
}

// resetBranch makes a branch the same as main.
func (f *Fake) resetBranch(name, branch string) {
	f.removeFiles(name, branch)
	f.branches[name+"@"+branch] = true
	f.copyFiles(name, "main", branch)
}

func (f *Fake) removeFiles(name, branch string) {
	for k := range f.files {
		if strings.HasPrefix(k, name+"@"+branch+"/") {
			delete(f.files, k)
		}
	}
}

func (f *Fake) moveBranch(w http.ResponseWriter, r *http.Request) {
	name, ok := f.mayWrite(w, r, false)
	if !ok {
		return
	}
	var in struct {
		Sha   string
		Force bool
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	branch := r.PathValue("branch")
	if !f.branches[name+"@"+branch] || in.Sha != f.head || !in.Force {
		reply(w, 422, map[string]string{"message": "Update is not a fast forward"})
		return
	}
	f.resetBranch(name, branch)
	reply(w, 200, map[string]string{"ref": "refs/heads/" + branch})
}

func (f *Fake) deleteBranch(w http.ResponseWriter, r *http.Request) {
	name, ok := f.mayWrite(w, r, false)
	if !ok {
		return
	}
	branch := r.PathValue("branch")
	if !f.branches[name+"@"+branch] {
		reply(w, 422, map[string]string{"message": "Reference does not exist"})
		return
	}
	delete(f.branches, name+"@"+branch)
	f.removeFiles(name, branch)
	for i := range f.pulls {
		if p := &f.pulls[i]; p.Repository == name && p.Head == branch {
			p.Open = false
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (f *Fake) listPulls(w http.ResponseWriter, r *http.Request) {
	name, ok := f.mayWrite(w, r, true)
	if !ok {
		return
	}
	q := r.URL.Query()
	list := []map[string]string{}
	for _, p := range f.pulls {
		if p.Repository == name && p.Open && q.Get("state") == "open" && q.Get("head") == r.PathValue("owner")+":"+p.Head && q.Get("base") == p.Base {
			list = append(list, map[string]string{"html_url": p.Address()})
		}
	}
	reply(w, 200, list)
}

func (f *Fake) openPull(w http.ResponseWriter, r *http.Request) {
	name, ok := f.mayWrite(w, r, true)
	if !ok {
		return
	}
	var in struct{ Title, Head, Base, Body string }
	_ = json.NewDecoder(r.Body).Decode(&in)
	if in.Title == "" || !f.branches[name+"@"+in.Head] || !f.hasBranch(name, in.Base) {
		reply(w, 422, map[string]string{"message": "Validation Failed"})
		return
	}
	p := Pull{name, in.Head, in.Base, in.Title, in.Body, len(f.pulls) + 1, true}
	f.pulls = append(f.pulls, p)
	reply(w, 201, map[string]string{"html_url": p.Address()})
}
