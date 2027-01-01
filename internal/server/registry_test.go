package server

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/savana-id/kontiner-cargo/internal/github/githubtest"
	"github.com/savana-id/kontiner-cargo/internal/registry"
	"github.com/savana-id/kontiner-cargo/internal/registry/harbortest"
)

const cargoURL = "https://cargo.example.com"

type registryAPI struct {
	githubAPI
	harbor *harbortest.Fake
	images *registry.Registry
}

// newRegistryAPI links the installation 7 to acme, which may use the
// repository 70, siti/shop. 71 is not picked.
func newRegistryAPI(t *testing.T) registryAPI {
	a := registryAPI{newGitHubAPI(t), harbortest.New(t), nil}
	images, err := registry.New(a.db, a.s.log, a.gh.App, a.s.cluster, // one logger, so that only one writes at a time
		registry.Settings{Audience: cargoURL, URL: "https://registry.example.com", User: harbortest.User, Password: harbortest.Password})
	if err != nil {
		t.Fatal(err)
	}
	images.API = a.harbor.URL
	a.images, a.s.registry = images, images
	a.gh.Install(7, githubtest.Installation{Account: "siti", Type: "User"})
	a.gh.Pick(7, 70, "siti/shop")
	a.relink("owner", "acme")
	a.application("owner", "acme", "siti/shop", 7)
	return a
}

func (a registryAPI) relink(key, tenant string) {
	a.Helper()
	if w := a.link(key, tenant, a.begin(key, tenant), a.gh.Code("siti"), 7); w.Code != 201 {
		a.Fatalf("got %d %s", w.Code, w.Body)
	}
}

func (a registryAPI) token(change map[string]any) string {
	a.Helper()
	return a.gh.Token(a.T, cargoURL, "siti/shop", 70, change)
}

func (a registryAPI) post(path, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", map[string]string{"": "/github/deploy", "login": "/github/registry-login", "logout": "/github/registry-logout", "variables": "/github/build-variables"}[path], strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	a.s.ServeHTTP(w, r)
	return w
}

func (a registryAPI) login(change map[string]any) registry.Login {
	a.Helper()
	w := a.post("login", a.token(change), "")
	var l registry.Login
	if err := json.Unmarshal(w.Body.Bytes(), &l); err != nil || w.Code != 200 {
		a.Fatalf("got %d %s", w.Code, w.Body)
	}
	return l
}

func (a registryAPI) clean() {
	a.Helper()
	if err := a.images.Clean(a.Context()); err != nil {
		a.Fatal(err)
	}
}

func (a registryAPI) robots(want int, when string) {
	a.Helper()
	if n := len(a.harbor.Robots()); n != want {
		a.Errorf("%s: %d robots, want %d", when, n, want)
	}
}

func TestRegistryLogin(t *testing.T) {
	a := newRegistryAPI(t)
	token := a.token(nil)
	w := a.post("login", token, "")
	var l registry.Login
	if err := json.Unmarshal(w.Body.Bytes(), &l); err != nil || w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	bots := a.harbor.Robots()
	if len(bots) != 1 || bots[0].Project != "cargo-acme" || bots[0].Name != l.Username || bots[0].Secret != l.Password ||
		l.Registry != "registry.example.com" || l.Repository != "registry.example.com/cargo-acme" || time.Until(l.ExpiresAt) > time.Hour {
		t.Errorf("got %+v, robots %+v", l, bots)
	}
	wantError(t, a.post("login", token, ""), http.StatusUnauthorized, CodeUnauthorized) // works once
	a.robots(1, "the token again")

	other := a.login(map[string]any{"aud": []string{"x", cargoURL}}) // another job of the run
	if list := a.harbor.Projects(); len(list) != 1 {
		t.Errorf("projects: %v", list)
	}
	body := `{"username":"` + l.Username + `"}`
	a.gh.Pick(7, 72, "siti/blog")
	for what, token := range map[string]string{
		"another run":        a.token(map[string]any{"run_id": "101"}),
		"another repository": a.gh.Token(t, cargoURL, "siti/blog", 72, nil),
	} {
		if w := a.post("logout", token, body); w.Code != 204 {
			t.Errorf("%s: got %d", what, w.Code)
		}
		a.robots(2, what)
	}
	for range 2 {
		if w := a.post("logout", a.token(nil), body); w.Code != 204 {
			t.Errorf("logout: got %d %s", w.Code, w.Body)
		}
	}
	if bots := a.harbor.Robots(); len(bots) != 1 || bots[0].Name != other.Username {
		t.Errorf("after the logout: %+v", bots)
	}
	wantError(t, a.post("login", token, ""), http.StatusUnauthorized, CodeUnauthorized) // also after the logout
	wantError(t, a.post("logout", a.token(nil), `{}`), http.StatusBadRequest, CodeInvalidRequest)
	if s := a.logs.String(); strings.Contains(s, "hunter2") || strings.Contains(s, l.Password) || strings.Contains(s, token) {
		t.Errorf("the log has a secret: %s", s)
	}
}

func TestWrongBuildTokens(t *testing.T) {
	a := newRegistryAPI(t)
	now := time.Now().Unix()
	good := a.token(nil)
	parts := strings.Split(good, ".")
	none := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	tokens := map[string]string{
		"nothing": "", "a key": a.keys["platform"], "no signature": parts[0] + "." + parts[1] + ".", "alg none": none + "." + parts[1] + ".",
		"claims of another": parts[0] + "." + strings.Split(a.token(map[string]any{"repository_id": "71"}), ".")[1] + "." + parts[2],
	}
	for what, change := range map[string]map[string]any{
		"HS256": {"header.alg": "HS256"}, "issuer": {"iss": "https://evil.example.com"}, "audience": {"aud": "https://github.com/siti"},
		"no audience": {"aud": nil}, "expired": {"exp": now - 1}, "too long": {"exp": now + 7200}, "no expiry": {"exp": 0}, "later": {"nbf": now + 200},
		"pull_request_target": {"event_name": "pull_request_target"}, "pull_request": {"event_name": "pull_request"}, "no ID": {"jti": ""},
		"no repository": {"repository_id": "x"}, "a path": {"repository": "../../app"}, "unknown key": {"header.kid": "evil"},
	} {
		tokens[what] = a.token(change)
	}
	for what, token := range tokens {
		w := a.post("login", token, "")
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s: got %d %s", what, w.Code, w.Body)
		}
	}
	a.robots(0, "wrong tokens")
	for range 5 {
		a.post("login", a.token(map[string]any{"header.kid": "evil"}), "")
	}
	if n := a.gh.KeysAsked(); n > 1 {
		t.Errorf("the keys were asked for %d times", n)
	}
}

func TestOnlyRepositoriesOfTheTenant(t *testing.T) {
	a := newRegistryAPI(t)
	refused := func(what, name string, id int64) {
		t.Helper()
		w := a.post("login", a.gh.Token(t, cargoURL, name, id, nil), "")
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: got %d %s", what, w.Code, w.Body)
		}
	}
	a.gh.Pick(7, 72, "siti/blog")
	refused("no application is built from it", "siti/blog", 72)
	for _, ref := range []string{"refs/heads/other", "refs/tags/main", "main", ""} {
		if w := a.post("login", a.token(map[string]any{"ref": ref}), ""); w.Code != http.StatusForbidden {
			t.Errorf("the ref %q: got %d %s", ref, w.Code, w.Body)
		}
	}
	refused("not picked", "siti/private", 71)
	refused("another one with this name now", "siti/shop", 71)
	a.gh.Install(8, githubtest.Installation{Account: "budi", Type: "User"})
	a.gh.Pick(8, 80, "budi/shop")
	refused("an installation of nobody", "budi/shop", 80)
	a.robots(0, "refused")

	// Whoever has it linked gets it, in their own project.
	a.want(204, "owner", "DELETE", installationsPath+"/7", "")
	refused("unlinked", "siti/shop", 70)
	a.relink("other-owner", "other")
	refused("no application of the new tenant", "siti/shop", 70)
	a.application("other-owner", "other", "siti/shop", 7)
	if l := a.login(nil); l.Repository != "registry.example.com/cargo-other" {
		t.Errorf("got %+v", l)
	}
}

func TestLoginsEnd(t *testing.T) {
	a := newRegistryAPI(t)
	hook := func(body string) {
		t.Helper()
		if w := a.hook("installation", body, a.gh.Sign(body)); w.Code != 204 {
			t.Fatalf("got %d %s", w.Code, w.Body)
		}
	}
	a.login(nil)
	a.clean()
	a.robots(1, "it runs")
	for what, end := range map[string]func(){
		"expired": func() {
			if _, err := a.db.Exec(t.Context(), "UPDATE registry_logins SET expires_at = now()"); err != nil {
				t.Fatal(err)
			}
		},
		"unlinked": func() { a.want(204, "owner", "DELETE", installationsPath+"/7", ""); a.relink("owner", "acme") },
		"suspended": func() {
			hook(`{"action":"suspend","installation":{"id":7,"suspended_at":"2027-01-01T00:00:00Z","updated_at":"2027-01-01T00:00:00Z"}}`)
			a.relink("owner", "acme")
		},
		"uninstalled": func() { hook(`{"action":"deleted","installation":{"id":7}}`); a.relink("owner", "acme") },
	} {
		a.login(nil)
		end()
		a.clean()
		a.robots(0, what)
	}

	// Harbor is down: it is tried again.
	a.login(nil)
	a.want(204, "owner", "DELETE", installationsPath+"/7", "")
	a.harbor.Down(true)
	if a.images.Clean(t.Context()) == nil {
		t.Error("no error")
	}
	a.harbor.Down(false)
	a.clean()
	a.robots(0, "Harbor is back")
	n := 0
	if err := a.db.QueryRow(t.Context(), "SELECT count(*) FROM registry_logins").Scan(&n); err != nil || n == 0 {
		t.Errorf("used tokens are forgotten too early: %d, %v", n, err)
	}
	if _, err := a.db.Exec(t.Context(), "UPDATE registry_logins SET expires_at = now() - interval '61 minutes'"); err != nil {
		t.Fatal(err)
	}
	a.clean()
	if err := a.db.QueryRow(t.Context(), "SELECT count(*) FROM registry_logins").Scan(&n); err != nil || n != 0 {
		t.Errorf("%d rows are left, %v", n, err)
	}
}

func TestUnlinkWhileARobotIsMade(t *testing.T) {
	a := newRegistryAPI(t)
	a.harbor.Made = func() { a.want(204, "owner", "DELETE", installationsPath+"/7", "") }
	if w := a.post("login", a.token(nil), ""); w.Code != http.StatusForbidden {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
	a.robots(0, "after the unlink")
}

func TestOneTokenAtOnce(t *testing.T) {
	a := newRegistryAPI(t)
	token := a.token(nil)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { a.post("login", token, "") })
	}
	wg.Wait()
	a.robots(1, "one token")
}

func TestHarborFails(t *testing.T) {
	a := newRegistryAPI(t)
	a.harbor.Down(true)
	wantError(t, a.post("login", a.token(nil), ""), http.StatusServiceUnavailable, CodeRegistryUnavailable)
	a.harbor.Down(false)
	a.gh.Down(true)
	wantError(t, a.post("login", a.token(nil), ""), http.StatusServiceUnavailable, CodeGitHubUnavailable)
	a.gh.Down(false)
	a.login(nil)
	a.s.registry = nil
	wantError(t, a.post("login", a.token(nil), ""), http.StatusNotImplemented, CodeNoRegistry)
}

func TestImagesOfTheTenantOnly(t *testing.T) {
	a := newRegistryAPI(t)
	digest := "@sha256:" + strings.Repeat("a", 64)
	for image, want := range map[string]int{
		"registry.example.com/cargo-acme/web":                    202,
		"registry.example.com/cargo-acme/shop/web:abc":           202,
		"docker.io/library/nginx":                                202,
		"registry.example.com.evil.com/cargo-other/web":          202, // another host
		"registry.example.com/cargo-other/web":                   400,
		"registry.example.com/cargo-acme-2/web":                  400,
		"registry.example.com/library/web":                       400,
		"registry.example.com/cargo-acme":                        400,
		"registry.example.com:443/cargo-other/web":               400,
		"registry.example.com./cargo-other/web":                  400,
		"registry.example.com/cargo-acme/../cargo-other/web":     400,
		"registry.example.com//cargo-other/web":                  400,
		"registry.example.com/cargo-acme//../../cargo-other/web": 400,
		"registry.example.com/./cargo-other/web":                 400,
	} {
		if w := a.call("owner", "POST", deploymentsPath, `{"image":"`+image+digest+`"}`); w.Code != want {
			t.Errorf("%s: got %d %s, want %d", image, w.Code, w.Body, want)
		}
	}
	a.want(202, "owner", "POST", deploymentsPath, `{}`) // the last one again
}
