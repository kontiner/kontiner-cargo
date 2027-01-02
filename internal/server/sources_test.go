package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kontiner/kontiner-cargo/internal/github/githubtest"
)

const (
	sourcePath   = appsPath + "/web/repository"
	workflowPath = ".github/workflows/kontiner-cargo.shop.production.web.yml"
	workflowFile = "siti/shop@main/" + workflowPath
)

func (a registryAPI) connect(key, tenant, body string) *httptest.ResponseRecorder {
	a.Helper()
	return a.call(key, "PUT", strings.Replace(sourcePath, "/acme/", "/"+tenant+"/", 1), body)
}

// application makes shop/production/web, built from a repository.
func (a registryAPI) application(key, tenant, repository string, installation int64) {
	a.Helper()
	at := func(path string) string { return strings.Replace(path, "/acme/", "/"+tenant+"/", 1) }
	a.want(201, key, "POST", at(projectsPath), `{"name":"shop"}`)
	a.want(201, key, "POST", at(environmentsPath), `{"name":"production"}`)
	a.want(201, key, "POST", at(appsPath), `{"name":"web"}`)
	if w := a.connect(key, tenant, fmt.Sprintf(`{"installationId":%d,"repository":%q}`, installation, repository)); w.Code != 200 {
		a.Fatalf("got %d %s", w.Code, w.Body)
	}
}

func TestConnectARepository(t *testing.T) {
	a := newRegistryAPI(t) // is connected
	text := a.gh.Files()[workflowFile]
	if !strings.Contains(text, `branches: ["main"]`) || !strings.Contains(text, `cargo-url: "`+cargoURL+`"`) || !strings.Contains(text, `directory: "."`) {
		t.Fatalf("got %s", text)
	}
	if b := a.want(200, "viewer", "GET", sourcePath, ""); !strings.HasPrefix(b, `{"installationId":7,"repository":"siti/shop","branch":"main","directory":".","workflow":"`+workflowPath+`","connectedAt":`) {
		t.Errorf("got %s", b)
	}
	const same = `{"installationId":7,"repository":"siti/shop"}`
	if w := a.connect("developer", "acme", same); w.Code != 403 {
		t.Errorf("a developer: got %d", w.Code)
	}
	if w := a.connect("owner", "acme", same); w.Code != 200 || a.gh.Writes() != 1 {
		t.Errorf("the same again: got %d, %d writes", w.Code, a.gh.Writes())
	}
	// Another application on the branch keeps the builds of it going.
	a.want(201, "owner", "POST", appsPath, `{"name":"api"}`)
	api := strings.Replace(sourcePath, "/web/", "/api/", 1)
	a.want(200, "owner", "PUT", api, same)
	a.login(nil)
	a.want(200, "owner", "DELETE", api, "")
	a.clean()
	a.robots(1, "one application is left")
	// A new directory changes the file. A new branch or repository moves it.
	a.gh.Pick(7, 72, "siti/blog")
	for i, c := range []struct{ body, file, want string }{
		{`{"installationId":7,"repository":"siti/shop","directory":"apps/web"}`, workflowFile, `directory: "apps/web"`},
		{`{"installationId":7,"repository":"siti/shop","branch":"release/1.0"}`, "siti/shop@release/1.0/" + workflowPath, `branches: ["release/1.0"]`},
		{`{"installationId":7,"repository":"siti/blog"}`, "siti/blog@main/" + workflowPath, `branches: ["main"]`},
	} {
		w := a.connect("owner", "acme", c.body)
		if files := a.gh.Files(); w.Code != 200 || len(files) != 1 || !strings.Contains(files[c.file], c.want) {
			t.Errorf("%d: got %d %s, files %v", i, w.Code, w.Body, files)
		}
	}
	a.clean()
	a.robots(0, "moved")
	// The old repository may not push any more.
	if w := a.post("login", a.token(nil), ""); w.Code != http.StatusForbidden {
		t.Errorf("the old repository: got %d %s", w.Code, w.Body)
	}

	if b := a.want(200, "owner", "DELETE", sourcePath, ""); !strings.Contains(b, `"workflowRemoved":true`) || len(a.gh.Files()) != 0 {
		t.Errorf("got %s, files %v", b, a.gh.Files())
	}
	a.want(404, "owner", "GET", sourcePath, "")
	a.want(404, "owner", "DELETE", sourcePath, "")
}

func TestWrongSources(t *testing.T) {
	a := newRegistryAPI(t)
	a.gh.Install(8, githubtest.Installation{Account: "budi", Type: "User"})
	a.gh.Pick(8, 80, "budi/shop")
	a.gh.Pick(7, 73, "siti/old")
	refused := func(what, body, message string) {
		t.Helper()
		w := a.connect("owner", "acme", body)
		if w.Code != 400 || !strings.Contains(w.Body.String(), message) {
			t.Errorf("%s: got %d %s", what, w.Code, w.Body)
		}
	}
	refused("an installation of nobody", `{"installationId":8,"repository":"budi/shop"}`, "installationId")
	refused("a public repository of another", `{"installationId":7,"repository":"budi/shop"}`, "pick it on GitHub")
	refused("no such repository", `{"installationId":7,"repository":"siti/none"}`, "pick it on GitHub")
	refused("archived", `{"installationId":7,"repository":"siti/old"}`, "archived")
	refused("a path", `{"installationId":7,"repository":"siti/.."}`, "owner/name")
	refused("a pattern", `{"installationId":7,"repository":"siti/shop","branch":"*"}`, "branch")
	refused("a script", `{"installationId":7,"repository":"siti/shop","directory":"\"; id"}`, "directory")
	refused("no such branch", `{"installationId":7,"repository":"siti/shop","branch":"none"}`, "the branch must exist")
	a.gh.Protect(true)
	a.gh.NoPulls(true)
	refused("protected", `{"installationId":7,"repository":"siti/shop","directory":"x"}`, "can open a pull request instead")
	a.gh.NoPulls(false)
	refused("no such branch, with the permission for pull requests", `{"installationId":7,"repository":"siti/shop","branch":"none"}`, "the branch must exist")
	a.gh.Protect(false)
	a.gh.ReadOnly(true)
	refused("no permission", `{"installationId":7,"repository":"siti/shop"}`, "accept all permissions")
	a.gh.ReadOnly(false)
	a.gh.SetFile("siti/shop", workflowPath, "name: mine\n")
	refused("a file of the customer", `{"installationId":7,"repository":"siti/shop"}`, "did not make")
	if b := a.want(200, "owner", "DELETE", sourcePath, ""); !strings.Contains(b, `"workflowRemoved":false`) || a.gh.Files()[workflowFile] != "name: mine\n" {
		t.Errorf("got %s, files %v", b, a.gh.Files())
	}
	a.gh.Down(true)
	wantError(t, a.connect("owner", "acme", `{"installationId":7,"repository":"siti/shop"}`), 503, CodeGitHubUnavailable)
}

func TestProtectedBranchGetsAPullRequest(t *testing.T) {
	a := newRegistryAPI(t)
	a.want(200, "owner", "DELETE", sourcePath, "")
	a.gh.Protect(true)
	const (
		body   = `{"installationId":7,"repository":"siti/shop"}`
		own    = "kontiner-cargo/shop.production.web/main"
		first  = `"pullRequest":"https://github.com/siti/shop/pull/1"`
		second = `"pullRequest":"https://github.com/siti/shop/pull/2"`
	)
	connect := func(body, want string) {
		t.Helper()
		if w := a.connect("owner", "acme", body); w.Code != 200 || !strings.Contains(w.Body.String(), want) || strings.Contains(w.Body.String(), "Declined") {
			t.Fatalf("got %d %s, want %s", w.Code, w.Body, want)
		}
	}
	hook := func(body string) {
		t.Helper()
		if w := a.hook("pull_request", body, a.gh.Sign(body)); w.Code != 204 {
			t.Fatalf("got %d %s", w.Code, w.Body)
		}
	}
	waits := func(want string) {
		t.Helper()
		if b := a.want(200, "viewer", "GET", sourcePath, ""); !strings.Contains(b, want) || want == "" && strings.Contains(b, "pullRequest") {
			t.Errorf("got %s, want %q", b, want)
		}
	}

	connect(body, first)
	p := a.gh.Pulls()
	if len(p) != 1 || p[0].Head != own || p[0].Base != "main" || !strings.Contains(p[0].Body, "Merge this to start the first build") {
		t.Fatalf("got %+v", p)
	}
	if files := a.gh.Files(); len(files) != 1 || !strings.Contains(files["siti/shop@"+own+"/"+workflowPath], `branches: ["main"]`) {
		t.Errorf("files %v", files)
	}
	waits(first)
	// A change goes to the same pull request.
	connect(`{"installationId":7,"repository":"siti/shop","directory":"apps/web"}`, first)
	if f := a.gh.Files()["siti/shop@"+own+"/"+workflowPath]; len(a.gh.Pulls()) != 1 || !strings.Contains(f, `directory: "apps/web"`) {
		t.Errorf("%d pull requests, file %s", len(a.gh.Pulls()), f)
	}

	// Declined, and another attempt, on the branch that is left.
	hook(a.gh.ClosePull(false))
	waits(first + `,"pullRequestDeclined":true`)
	connect(body, second)
	// Events of others change nothing.
	hook(`{"action":"closed","pull_request":{"html_url":"https://github.com/siti/shop/pull/2","merged":true},"repository":{"id":999}}`)
	hook(`{"action":"closed","pull_request":{"html_url":"https://github.com/siti/shop/pull/9","merged":true},"repository":{"id":71}}`)
	hook(`{"action":"synchronize","pull_request":{"html_url":"https://github.com/siti/shop/pull/2","merged":false},"repository":{"id":71}}`)
	waits(second)
	if w := a.hook("pull_request", `{}`, a.gh.Sign(`{}`)); w.Code != 400 {
		t.Errorf("no pull request: got %d", w.Code)
	}
	hook(a.gh.ClosePull(true))
	waits("")
	if !strings.Contains(a.gh.Files()[workflowFile], `directory: "."`) {
		t.Errorf("files %v", a.gh.Files())
	}
	connect(body, `"branch":"main"`) // is the same already
	if len(a.gh.Pulls()) != 2 {
		t.Errorf("got %+v", a.gh.Pulls())
	}

	// Another branch gets its own, and to disconnect closes it.
	connect(`{"installationId":7,"repository":"siti/shop","branch":"release/1.0"}`, `/pull/3"`)
	if p := a.gh.Pulls()[2]; !p.Open || p.Base != "release/1.0" {
		t.Errorf("got %+v", p)
	}
	a.want(200, "owner", "DELETE", sourcePath, "")
	if p := a.gh.Pulls()[2]; p.Open {
		t.Error("the pull request is still open")
	}
}

func TestDisconnectWithoutGitHub(t *testing.T) {
	a := newRegistryAPI(t)
	a.login(nil)
	a.gh.Down(true)
	if b := a.want(200, "owner", "DELETE", sourcePath, ""); !strings.Contains(b, `"workflowRemoved":false`) {
		t.Errorf("got %s", b)
	}
	a.clean()
	a.robots(0, "disconnected")
	a.gh.Down(false)
	if w := a.post("login", a.token(nil), ""); w.Code != http.StatusForbidden {
		t.Errorf("the file that stayed can push: %d %s", w.Code, w.Body)
	}
}

func TestDeletedApplicationsAreNotBuilt(t *testing.T) {
	a := newRegistryAPI(t)
	a.want(202, "owner", "DELETE", appsPath+"/web", "")
	if len(a.gh.Files()) != 0 {
		t.Errorf("files %v", a.gh.Files())
	}
	if w := a.post("login", a.token(nil), ""); w.Code != http.StatusForbidden {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
}

func TestListRepositories(t *testing.T) {
	a := newRegistryAPI(t)
	a.gh.Pick(7, 72, "siti/blog")
	const path = installationsPath + "/7/repositories"
	if b := a.want(200, "owner", "GET", path+"?limit=1", ""); !strings.HasPrefix(b, `{"repositories":[{"id":72,"name":"siti/blog","private":true,"defaultBranch":"main"}],"next":2}`) {
		t.Errorf("got %s", b)
	}
	if b := a.want(200, "owner", "GET", path+"?limit=1&page=2", ""); !strings.Contains(b, `"siti/shop"`) || strings.Contains(b, "next") {
		t.Errorf("got %s", b)
	}
	a.want(403, "developer", "GET", path, "")
	a.want(404, "other-owner", "GET", "/v1/tenants/other/github/installations/7/repositories", "")
	a.want(404, "owner", "GET", installationsPath+"/x/repositories", "")
	a.want(400, "owner", "GET", path+"?page=0", "")
}
