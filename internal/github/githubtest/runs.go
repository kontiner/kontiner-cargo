package githubtest

import (
	"net/http"
	"strconv"
	"strings"
)

// SetRun sets what GitHub answers for a run of a workflow.
func (f *Fake) SetRun(id int64, run map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[id] = run
}

// SetHead sets the newest commit of the branch main. It is the one of the
// tokens at first.
func (f *Fake) SetHead(commit string) { f.mu.Lock(); defer f.mu.Unlock(); f.head = commit }

func (f *Fake) ref(w http.ResponseWriter, r *http.Request) {
	repo := f.picked[r.PathValue("owner")+"/"+r.PathValue("repo")]
	if f.head == "" || !strings.HasSuffix(r.Header.Get("Authorization"), "_"+strconv.FormatInt(repo.id, 10)) {
		reply(w, 404, map[string]string{"message": "Not Found"})
		return
	}
	reply(w, 200, map[string]any{"ref": "refs/heads/main", "object": map[string]string{"type": "commit", "sha": f.head}})
}

func (f *Fake) run(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("run"), 10, 64)
	repo := f.picked[r.PathValue("owner")+"/"+r.PathValue("repo")]
	run, ok := f.runs[id]
	if !ok || !strings.HasSuffix(r.Header.Get("Authorization"), "_"+strconv.FormatInt(repo.id, 10)) {
		reply(w, 404, map[string]string{"message": "Not Found"})
		return
	}
	reply(w, 200, run)
}
