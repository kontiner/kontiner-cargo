package server

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/savana-id/kontiner-cargo/internal/github/githubtest"
)

const (
	linksPath         = "/v1/tenants/acme/github/links"
	installationsPath = "/v1/tenants/acme/github/installations"
)

type githubAPI struct {
	*api
	gh *githubtest.Fake
}

func newGitHubAPI(t *testing.T) githubAPI {
	a := newAPI(t)
	gh := githubtest.New(t)
	a.s.github = gh.App
	return githubAPI{a, gh}
}

// begin returns the state of a new link of a tenant.
func (a githubAPI) begin(key, tenant string) string {
	a.Helper()
	var l struct{ State, InstallURL, AuthorizeURL string }
	if err := json.Unmarshal([]byte(a.want(201, key, "POST", "/v1/tenants/"+tenant+"/github/links", "")), &l); err != nil {
		a.Fatal(err)
	}
	for _, s := range []string{l.InstallURL, l.AuthorizeURL} {
		if u, err := url.Parse(s); err != nil || u.Query().Get("state") != l.State {
			a.Errorf("%s: %v", s, err)
		}
	}
	return l.State
}

func (a githubAPI) link(key, tenant, state, code string, id int64) *httptest.ResponseRecorder {
	a.Helper()
	return a.call(key, "POST", "/v1/tenants/"+tenant+"/github/installations", fmt.Sprintf(`{"state":%q,"code":%q,"installationId":%d}`, state, code, id))
}

func (a githubAPI) linked(tenant string) string {
	a.Helper()
	return a.want(200, "platform", "GET", "/v1/tenants/"+tenant+"/github/installations", "")
}

func (a githubAPI) hook(event, body, signature string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/github/webhook", strings.NewReader(body))
	r.Header.Set("X-GitHub-Event", event)
	r.Header.Set("X-Hub-Signature-256", signature)
	w := httptest.NewRecorder()
	a.s.ServeHTTP(w, r)
	return w
}

func TestLinkAnInstallation(t *testing.T) {
	a := newGitHubAPI(t)
	a.gh.Install(7, githubtest.Installation{Account: "siti", Type: "User"})
	a.want(403, "developer", "POST", linksPath, "")
	state := a.begin("owner", "acme")
	w := a.link("owner", "acme", state, a.gh.Code("siti"), 7)
	if b := w.Body.String(); w.Code != 201 || !strings.HasPrefix(b, `{"id":7,"account":"siti","accountType":"User","suspended":false,`) {
		t.Fatalf("got %d %s", w.Code, b)
	}
	if b := a.want(200, "viewer", "GET", installationsPath, ""); !strings.Contains(b, `"id":7`) {
		t.Errorf("got %s", b)
	}

	// The state worked once.
	wantError(t, a.link("owner", "acme", state, a.gh.Code("siti"), 7), http.StatusBadRequest, CodeInvalidRequest)
	// The same tenant may link it again, also without saying which.
	if w := a.link("owner", "acme", a.begin("owner", "acme"), a.gh.Code("siti"), 0); w.Code != 201 {
		t.Errorf("again: %d %s", w.Code, w.Body)
	}
	// Another may not, until it is unlinked.
	wantError(t, a.link("other-owner", "other", a.begin("other-owner", "other"), a.gh.Code("siti"), 7), http.StatusConflict, CodeLinkedElsewhere)
	if b := a.linked("other"); strings.Contains(b, `"id"`) {
		t.Errorf("other has %s", b)
	}
	a.want(403, "developer", "DELETE", installationsPath+"/7", "")
	wantError(t, a.call("other-owner", "DELETE", "/v1/tenants/other/github/installations/7", ""), http.StatusNotFound, CodeNotFound)
	wantError(t, a.call("owner", "DELETE", installationsPath+"/x", ""), http.StatusNotFound, CodeNotFound)
	a.want(204, "owner", "DELETE", installationsPath+"/7", "")
	if w := a.link("other-owner", "other", a.begin("other-owner", "other"), a.gh.Code("siti"), 7); w.Code != 201 {
		t.Errorf("after the unlink: %d %s", w.Code, w.Body)
	}
	a.want(202, "platform", "DELETE", "/v1/tenants/other?deleteImages=true", "") // with its link

	if s := a.logs.String(); strings.Contains(s, "hunter2") || strings.Contains(s, "ghu_") || strings.Contains(s, state) {
		t.Errorf("the log has a secret: %s", s)
	}
}

func TestStateBelongsToATenantAndExpires(t *testing.T) {
	a := newGitHubAPI(t)
	a.gh.Install(7, githubtest.Installation{Account: "siti", Type: "User"})
	state := a.begin("owner", "acme")
	wantError(t, a.link("other-owner", "other", state, a.gh.Code("siti"), 7), http.StatusBadRequest, CodeInvalidRequest)
	wantError(t, a.link("owner", "acme", "made-up", a.gh.Code("siti"), 7), http.StatusBadRequest, CodeInvalidRequest)
	wantError(t, a.link("owner", "acme", "", "", 7), http.StatusBadRequest, CodeInvalidRequest)
	if _, err := a.db.Exec(t.Context(), "UPDATE github_links SET expires_at = now()"); err != nil {
		t.Fatal(err)
	}
	wantError(t, a.link("owner", "acme", state, a.gh.Code("siti"), 7), http.StatusBadRequest, CodeInvalidRequest)
}

// Anybody can send any installation ID, so GitHub must say that it is theirs.
func TestWhoMayLink(t *testing.T) {
	a := newGitHubAPI(t)
	both := map[string]bool{"admin": true, "member": false}
	many := make([]map[string]bool, 250)
	for i := range many {
		many[i] = both
	}
	last := append(append([]map[string]bool{}, many...), map[string]bool{"admin": false})
	for id, i := range map[int64]githubtest.Installation{
		1: {Account: "victim", Type: "User", Repos: []map[string]bool{{"helper": false}, {}}},
		2: {Account: "victim", Type: "User", Repos: []map[string]bool{{"helper": true}, {}}},
		3: {Account: "org", Type: "Organization", Repos: many},
		4: {Account: "org", Type: "Organization", Repos: last},
		5: {Account: "org", Type: "Organization", Suspended: true, Repos: many},
		6: {Account: "org", Type: "Organization", Repos: make([]map[string]bool, 1001)},
	} {
		if id == 6 {
			i.Repos[0] = both
		}
		a.gh.Install(id, i)
	}
	state := a.begin("owner", "acme")
	for _, c := range []struct {
		user string
		id   int64
		ok   bool
	}{
		{"attacker", 1, false},
		{"helper", 1, false}, // only reads one repository
		{"helper", 2, false}, // administers one, but does not see the other
		{"member", 3, false},
		{"admin", 4, false}, // only reads the last one
		{"admin", 5, false}, // suspended
		{"admin", 6, false}, // too many
		{"admin", 99, false},
		{"admin", 3, true},
	} {
		w := a.link("owner", "acme", state, a.gh.Code(c.user), c.id)
		if c.ok != (w.Code == 201) || !c.ok && w.Code != 400 {
			t.Errorf("%s, %d: got %d %s", c.user, c.id, w.Code, w.Body)
		}
	}
	if b := a.linked("acme"); strings.Count(b, `"id"`) != 1 {
		t.Errorf("got %s", b)
	}
}

func TestSeveralInstallations(t *testing.T) {
	a := newGitHubAPI(t)
	a.gh.Install(1, githubtest.Installation{Account: "siti", Type: "User"})
	a.gh.Install(2, githubtest.Installation{Account: "org", Type: "Organization", Repos: []map[string]bool{{"siti": true}}})
	state := a.begin("owner", "acme")
	w := a.link("owner", "acme", state, a.gh.Code("siti"), 0)
	wantError(t, w, http.StatusConflict, CodeSeveralInstallations)
	if b := w.Body.String(); !strings.Contains(b, "1 (siti)") || !strings.Contains(b, "2 (org)") {
		t.Errorf("got %s", b)
	}
	if w := a.link("owner", "acme", state, a.gh.Code("siti"), 2); w.Code != 201 { // the state is not used up
		t.Errorf("got %d %s", w.Code, w.Body)
	}
}

func TestGitHubFails(t *testing.T) {
	a := newGitHubAPI(t)
	a.gh.Install(7, githubtest.Installation{Account: "siti", Type: "User"})
	state := a.begin("owner", "acme")
	wantError(t, a.link("owner", "acme", state, "wrong", 7), http.StatusBadRequest, CodeInvalidRequest)
	a.gh.Down(true)
	wantError(t, a.link("owner", "acme", state, a.gh.Code("siti"), 7), http.StatusServiceUnavailable, CodeGitHubUnavailable)
	a.gh.Down(false)
	if w := a.link("owner", "acme", state, a.gh.Code("siti"), 7); w.Code != 201 {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
}

func TestNoGitHubApp(t *testing.T) {
	a := newAPI(t)
	wantError(t, a.call("owner", "POST", linksPath, ""), http.StatusNotImplemented, CodeNoGitHub)
	wantError(t, a.call("owner", "POST", installationsPath, `{"state":"x","code":"y"}`), http.StatusNotImplemented, CodeNoGitHub)
	wantError(t, do(a.s, "POST", "/github/webhook"), http.StatusNotImplemented, CodeNoGitHub)
	a.want(200, "owner", "GET", installationsPath, "")
}

// Two tenants bring the same installation at the same time.
func TestLinkAtOnce(t *testing.T) {
	a := newGitHubAPI(t)
	a.gh.Install(7, githubtest.Installation{Account: "siti", Type: "User"})
	keys := map[string]string{"acme": "owner", "other": "other-owner"}
	states := map[string]string{}
	for tenant, key := range keys {
		states[tenant] = a.begin(key, tenant)
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	got := map[int]int{}
	for tenant, key := range maps.All(keys) {
		for range 3 { // and each state several times
			code := a.gh.Code("siti")
			wg.Go(func() {
				w := a.link(key, tenant, states[tenant], code, 7)
				mu.Lock()
				defer mu.Unlock()
				got[w.Code]++
			})
		}
	}
	wg.Wait()
	if n := strings.Count(a.linked("acme")+a.linked("other"), `"id"`); n != 1 || got[201] != 1 || got[500] != 0 {
		t.Errorf("%d links, answers %v", n, got)
	}
}

func TestGitHubWebhook(t *testing.T) {
	a := newGitHubAPI(t)
	a.gh.Install(7, githubtest.Installation{Account: "siti", Type: "User"})
	if w := a.link("owner", "acme", a.begin("owner", "acme"), a.gh.Code("siti"), 7); w.Code != 201 {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	body := func(action, suspended, updated string) string {
		return `{"action":"` + action + `","installation":{"id":7,"account":{"id":1,"login":"siti","type":"User"},"suspended_at":` + suspended + `,"updated_at":"` + updated + `"}}`
	}
	send := func(event, body string) {
		t.Helper()
		if w := a.hook(event, body, a.gh.Sign(body)); w.Code != 204 {
			t.Errorf("%s: got %d %s", event, w.Code, w.Body)
		}
	}
	suspended := func(when string, want bool) {
		t.Helper()
		if b := a.linked("acme"); !strings.Contains(b, fmt.Sprintf(`"suspended":%v`, want)) {
			t.Errorf("%s: %s", when, b)
		}
	}

	deleted := body("deleted", "null", "2026-12-02T00:00:00Z")
	good := a.gh.Sign(deleted)
	for _, signature := range []string{"", "sha256=", "sha256=00", good + "00", strings.TrimPrefix(good, "sha256="), a.gh.Sign(deleted + " ")} {
		wantError(t, a.hook("installation", deleted, signature), http.StatusUnauthorized, CodeUnauthorized)
	}
	suspended("wrong signatures change nothing", false)

	suspend := body("suspend", `"2026-12-03T00:00:00Z"`, "2026-12-03T00:00:00Z")
	send("installation", suspend)
	suspended("suspended", true)
	send("installation", body("unsuspend", "null", "2026-12-04T00:00:00Z"))
	suspended("not any more", false)
	send("installation", suspend)
	suspended("an old one comes again", false)
	send("push", `{"anything":1}`)
	send("ping", "not json")
	wantError(t, a.hook("installation", "not json", a.gh.Sign("not json")), http.StatusBadRequest, CodeInvalidRequest)

	send("installation", deleted)
	send("installation", deleted)
	if b := a.linked("acme"); strings.Contains(b, `"id"`) {
		t.Errorf("after the delete: %s", b)
	}
	send("installation", suspend) // of one that nobody has
	big := strings.Repeat(" ", maxWebhook+1)
	wantError(t, a.hook("installation", big, a.gh.Sign(big)), http.StatusBadRequest, CodeInvalidRequest)
}
