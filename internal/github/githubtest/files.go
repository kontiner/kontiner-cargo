package githubtest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

// Protect refuses every change of files on main and release/1.0, as the rules
// of a branch can.
func (f *Fake) Protect(on bool) { f.mu.Lock(); defer f.mu.Unlock(); f.protected = on }

// ReadOnly makes installations not have the permission to write.
func (f *Fake) ReadOnly(on bool) { f.mu.Lock(); defer f.mu.Unlock(); f.readOnly = on }

// SetFile writes a file as a customer would. The branch is main.
func (f *Fake) SetFile(repository, path, content string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[repository+"@main/"+path] = content
}

// Files returns all files, as owner/name@branch/path.
func (f *Fake) Files() map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	all := map[string]string{}
	for k, v := range f.files {
		all[k] = v
	}
	return all
}

// Writes says how often a file was changed or deleted.
func (f *Fake) Writes() int { f.mu.Lock(); defer f.mu.Unlock(); return f.writes }

// Everybody can read a repository, but only a token for it can write.
func (f *Fake) repository(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("owner") + "/" + r.PathValue("repo")
	repo, ok := f.picked[name]
	if !ok || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ghs_") {
		reply(w, 404, map[string]string{"message": "Not Found"})
		return
	}
	reply(w, 200, remote(name, repo))
}

func remote(name string, repo repository) map[string]any {
	return map[string]any{"id": repo.id, "full_name": name, "private": true, "default_branch": "main", "archived": strings.HasSuffix(name, "/old")}
}

func (f *Fake) contents(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("owner") + "/" + r.PathValue("repo")
	_, token, _ := strings.Cut(r.Header.Get("Authorization"), "Bearer ghs_")
	_, id, _ := strings.Cut(token, "_")
	if id == "" || id != strconv.FormatInt(f.picked[name].id, 10) {
		reply(w, 404, map[string]string{"message": "Not Found"})
		return
	}
	var in struct{ Message, Content, Branch, Sha string }
	if r.Method == http.MethodGet {
		in.Branch = r.URL.Query().Get("ref")
	} else if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Message == "" {
		reply(w, 422, map[string]string{"message": "Invalid request"})
		return
	}
	key := name + "@" + in.Branch + "/" + r.PathValue("path")
	old, exists := f.files[key]
	sum := sha256.Sum256([]byte(old))
	sha := hex.EncodeToString(sum[:])
	switch {
	case !f.hasBranch(name, in.Branch), r.Method != http.MethodPut && !exists:
		reply(w, 404, map[string]string{"message": "Not Found"})
		return
	case r.Method == http.MethodGet:
		text := base64.StdEncoding.EncodeToString([]byte(old))
		reply(w, 200, map[string]string{"sha": sha, "content": text[:min(60, len(text))] + "\n" + text[min(60, len(text)):]})
		return
	case f.protected && !f.branches[name+"@"+in.Branch], exists && in.Sha != sha:
		reply(w, 409, map[string]string{"message": "Conflict"})
		return
	}
	f.writes++
	if r.Method == http.MethodDelete {
		delete(f.files, key)
		reply(w, 200, map[string]any{"content": nil})
		return
	}
	b, _ := base64.StdEncoding.DecodeString(in.Content)
	f.files[key] = string(b)
	status := 201
	if exists {
		status = 200
	}
	reply(w, status, map[string]any{"content": map[string]string{}})
}
