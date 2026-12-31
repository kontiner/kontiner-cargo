package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/savana-id/kontiner-cargo/internal/build"
)

const (
	buildsPath = appsPath + "/web/builds"
	pushed     = `{"digest":"sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`
)

// run is what GitHub says about a run of the workflow, with other fields than
// the usual ones in change.
func run(id, attempt int, status, conclusion string, change map[string]any) map[string]any {
	r := map[string]any{"id": id, "run_attempt": attempt, "head_sha": strings.Repeat("c", 40), "head_branch": "main", "path": workflowPath,
		"display_title": "Fix the cart", "html_url": fmt.Sprintf("https://github.com/siti/shop/actions/runs/%d", id), "event": "push",
		"status": status, "conclusion": nil, "created_at": "2027-01-01T00:00:00Z", "updated_at": "2027-01-01T00:05:00Z"}
	if conclusion != "" {
		r["conclusion"] = conclusion
	}
	for k, v := range change {
		r[k] = v
	}
	return r
}

func (a registryAPI) event(repository int, r map[string]any) {
	a.Helper()
	b, err := json.Marshal(map[string]any{"action": "x", "workflow_run": r, "repository": map[string]any{"id": repository, "full_name": "siti/shop"},
		"installation": map[string]any{"id": 7}})
	if err != nil {
		a.Fatal(err)
	}
	if w := a.hook("workflow_run", string(b), a.gh.Sign(string(b))); w.Code != 204 {
		a.Fatalf("got %d %s", w.Code, w.Body)
	}
}

func (a registryAPI) builds() (list []build.Build) {
	a.Helper()
	var out struct{ Builds []build.Build }
	if err := json.Unmarshal([]byte(a.want(200, "viewer", "GET", buildsPath, "")), &out); err != nil {
		a.Fatal(err)
	}
	return out.Builds
}

func (a registryAPI) finish(change map[string]any) *httptest.ResponseRecorder {
	a.Helper()
	return a.post("", a.token(change), pushed)
}

func TestFromPushToRunning(t *testing.T) {
	a := newPullAPI(t)
	a.event(70, run(100, 1, "queued", "", nil))
	if b := a.builds(); len(b) != 1 || b[0].State != build.Queued || b[0].ID != "100" || b[0].Title != "Fix the cart" || b[0].URL != "https://github.com/siti/shop/actions/runs/100" {
		t.Fatalf("got %+v", b)
	}
	a.event(70, run(100, 1, "in_progress", "", nil))
	a.event(70, run(100, 1, "queued", "", nil)) // late
	if b := a.builds(); b[0].State != build.Running {
		t.Errorf("got %+v", b)
	}

	w := a.finish(nil)
	image := strings.Replace(privateImage, "@", ":"+strings.Repeat("c", 40)+"@", 1)
	var out build.Pushed
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 || out.Image != image || out.Deployment == nil {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	if w := a.finish(nil); w.Code != 200 || !strings.Contains(w.Body.String(), out.Deployment.ID) {
		t.Errorf("sent again: %d %s", w.Code, w.Body)
	}
	a.event(70, run(100, 1, "completed", "success", nil))
	a.event(70, run(100, 1, "in_progress", "", nil)) // late
	a.eventually("it runs", func() bool {
		b := a.builds()
		return b[0].Deployment != nil && b[0].Deployment.State == "succeeded"
	})
	if b := a.builds()[0]; b.State != build.Succeeded || b.FinishedAt == nil || b.Image != image || b.Deployment.ID != out.Deployment.ID {
		t.Errorf("got %+v", b)
	}
	if !strings.Contains(a.cluster.Manifest(a.box()), image) || a.secret(a.box()) == "" {
		t.Errorf("got %s", a.cluster.Manifest(a.box()))
	}
	if n := strings.Count(a.want(200, "owner", "GET", deploymentsPath, ""), `"id"`); n != 1 {
		t.Errorf("%d deployments", n)
	}
	if b := a.want(200, "owner", "GET", "/v1/tenants/acme/activity", ""); !strings.Contains(b, "GitHub Actions, run 100") {
		t.Errorf("got %s", b)
	}

	// Somebody starts the run again.
	a.event(70, run(100, 2, "queued", "", nil))
	if b := a.builds(); len(b) != 1 || b[0].Attempt != 2 || b[0].State != build.Queued || b[0].Image != "" || b[0].Deployment != nil || b[0].FinishedAt != nil {
		t.Errorf("got %+v", b)
	}
	wantError(t, a.finish(nil), http.StatusBadRequest, CodeInvalidRequest) // the first attempt
	if w := a.finish(map[string]any{"run_attempt": "2"}); w.Code != 200 || strings.Contains(w.Body.String(), out.Deployment.ID) {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
}

func TestAutomaticDeploysAreOff(t *testing.T) {
	a := newRegistryAPI(t)
	a.want(200, "owner", "PUT", appsPath+"/web/automatic-deploys", `{"enabled":false}`)
	w := a.finish(nil) // the webhook did not come
	if w.Code != 200 || strings.Contains(w.Body.String(), `"deployment"`) {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	b := a.builds()
	if len(b) != 1 || b[0].State != build.Running || b[0].Image == "" || b[0].Deployment != nil || b[0].NotDeployed != "Automatic deploys were off." || !strings.HasSuffix(b[0].URL, "/siti/shop/actions/runs/100") {
		t.Fatalf("got %+v", b)
	}
	// To send it again deploys nothing either, also if they are on now.
	a.want(200, "owner", "PUT", appsPath+"/web/automatic-deploys", `{"enabled":true}`)
	if w := a.finish(nil); w.Code != 200 || strings.Contains(w.Body.String(), `"deployment"`) {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
	a.want(202, "owner", "POST", deploymentsPath, `{"image":"`+b[0].Image+`"}`) // by hand
}

func TestWhichBuildsMayDeploy(t *testing.T) {
	a := newRegistryAPI(t)
	other := "siti/shop/.github/workflows/"
	for what, change := range map[string]map[string]any{
		"another branch":        {"ref": "refs/heads/x"},
		"another application":   {"workflow_ref": other + "kontiner-cargo.shop.production.api.yml@refs/heads/main"},
		"a workflow of another": {"workflow_ref": other + "test.yml@refs/heads/main"},
		"no workflow":           {"workflow_ref": ""},
	} {
		if w := a.finish(change); w.Code != http.StatusForbidden {
			t.Errorf("%s: got %d %s", what, w.Code, w.Body)
		}
	}
	for _, body := range []string{`{}`, `{"digest":"latest"}`, `{"digest":"sha256:` + strings.Repeat("a", 64) + `\n"}`} {
		wantError(t, a.post("", a.token(nil), body), http.StatusBadRequest, CodeInvalidRequest)
	}
	for _, attempt := range []string{"", "0", "x"} {
		wantError(t, a.finish(map[string]any{"run_attempt": attempt}), http.StatusUnauthorized, CodeUnauthorized)
	}
	wantError(t, a.finish(map[string]any{"iss": "x"}), http.StatusUnauthorized, CodeUnauthorized)
	if len(a.builds()) != 0 {
		t.Errorf("got %+v", a.builds())
	}
}

func TestEventsOfOtherWorkflows(t *testing.T) {
	a := newRegistryAPI(t)
	a.event(71, run(1, 1, "queued", "", nil))
	a.event(70, run(1, 1, "queued", "", map[string]any{"path": ".github/workflows/test.yml"}))
	a.event(70, run(1, 1, "queued", "", map[string]any{"head_branch": "x"}))
	if b := a.builds(); len(b) != 0 {
		t.Errorf("got %+v", b)
	}
	a.event(70, run(1, 1, "completed", "timed_out", map[string]any{"path": workflowPath + "@main", "display_title": "a\x00" + strings.Repeat("é", 300) + "\nb"}))
	a.event(70, run(2, 1, "completed", "cancelled", nil))
	b := a.builds()
	if len(b) != 2 || b[0].State != build.Cancelled || b[1].State != build.Failed || b[1].Reason != "GitHub says: timed_out" || b[1].Title != "a"+strings.Repeat("é", 199) {
		t.Errorf("got %+v", b)
	}
	if s := a.want(200, "viewer", "GET", buildsPath+"?limit=1", ""); !strings.Contains(s, `"next":"2"`) {
		t.Errorf("got %s", s)
	}
	if s := a.want(200, "viewer", "GET", buildsPath+"?limit=1&before=2", ""); !strings.Contains(s, `"id":"1"`) || strings.Contains(s, "next") {
		t.Errorf("got %s", s)
	}
	const bad = `{"workflow_run":[]}`
	if w := a.hook("workflow_run", bad, a.gh.Sign(bad)); w.Code != 400 {
		t.Errorf("got %d", w.Code)
	}
}

func TestLostWebhooks(t *testing.T) {
	a := newRegistryAPI(t)
	check := func() {
		t.Helper()
		if err := build.Check(t.Context(), a.db, a.gh.App); err != nil {
			t.Fatal(err)
		}
	}
	for id := range 4 {
		a.event(70, run(id+1, 1, "in_progress", "", nil))
	}
	a.exec("UPDATE builds SET created_at = now()")
	a.finish(map[string]any{"run_id": "4"})
	a.gh.SetRun(1, run(1, 1, "completed", "failure", nil))
	a.gh.SetRun(2, run(2, 1, "in_progress", "", nil))
	check()
	if b := a.builds(); b[3].State != build.Running {
		t.Errorf("asked too early: %+v", b[3])
	}
	states := func(want ...build.State) {
		t.Helper()
		for i, b := range a.builds() { // the newest first
			if b.State != want[i] {
				t.Errorf("build %s: %s %s, want %s", b.ID, b.State, b.Reason, want[i])
			}
		}
	}
	a.exec("UPDATE builds SET heard_at = now() - interval '11 minutes'")
	check()
	states(build.Running, build.Running, build.Running, build.Failed)
	a.exec("UPDATE builds SET heard_at = now() - interval '11 minutes', created_at = now() - interval '3 hours'")
	check() // GitHub knows nothing of 3 and 4, and 4 pushed
	states(build.Succeeded, build.Failed, build.Running, build.Failed)

	a.want(204, "owner", "DELETE", installationsPath+"/7", "")
	a.exec("UPDATE builds SET heard_at = now() - interval '11 minutes'")
	check()
	states(build.Succeeded, build.Failed, build.Failed, build.Failed)
}

func TestOnlyTheNewestCommitDeploysItself(t *testing.T) {
	a := newRegistryAPI(t)
	for i, head := range []string{"", strings.Repeat("d", 40)} { // "" is a branch that is gone
		a.gh.SetHead(head)
		if w := a.finish(map[string]any{"run_id": fmt.Sprint(i + 1)}); w.Code != 200 || strings.Contains(w.Body.String(), `"deployment"`) || !strings.Contains(w.Body.String(), "not the newest") {
			t.Errorf("head %q: got %d %s", head, w.Code, w.Body)
		}
	}
	if b := a.builds(); len(b) != 2 || b[0].Image == "" || !strings.Contains(b[0].NotDeployed, "not the newest") {
		t.Errorf("got %+v", b)
	}
	if b := a.want(200, "owner", "GET", deploymentsPath, ""); strings.Contains(b, `"id"`) {
		t.Errorf("got %s", b)
	}
	// Without a commit in the token nothing is certain.
	a.gh.SetHead("")
	if w := a.finish(map[string]any{"run_id": "3", "workflow_sha": ""}); strings.Contains(w.Body.String(), `"deployment"`) {
		t.Errorf("got %s", w.Body)
	}
	// It is the newest again, but only a new attempt asks again.
	a.gh.SetHead(strings.Repeat("c", 40))
	if w := a.finish(map[string]any{"run_id": "1", "run_attempt": "2"}); w.Code != 200 || !strings.Contains(w.Body.String(), `"deployment"`) || strings.Contains(w.Body.String(), "notDeployed") {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
	if b := a.builds(); len(b) != 3 || b[2].Attempt != 2 || b[2].Deployment == nil || b[2].NotDeployed != "" {
		t.Errorf("got %+v", b)
	}
}
