package server

import (
	"strings"
	"testing"
)

func TestBuildVariables(t *testing.T) {
	a := newRegistryAPI(t)
	path := appsPath + "/web/variables"
	if b := a.want(200, "owner", "PATCH", path, `{"set":[{"name":"LEVEL","value":"info","secret":false},{"name":"KEY","value":"hunter2","secret":true}]}`); strings.Contains(b, "notice") {
		t.Errorf("got %s", b)
	}
	if w := a.post("variables", a.token(nil), ""); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"variables":[]}` {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
	// Whoever sets one, or looks at them, sees who can read it.
	for _, b := range []string{
		a.want(200, "owner", "PATCH", path, `{"set":[{"name":"API","value":"https://a.example.com/?a=1&b=\"2\"\n","secret":false,"build":true}]}`),
		a.want(200, "developer", "GET", path, ""),
	} {
		if !strings.Contains(b, `"notice":"Everyone who can read the image`) || !strings.Contains(b, `"name":"API","secret":false,"build":true`) {
			t.Errorf("got %s", b)
		}
	}
	// Another application has its own.
	a.want(201, "owner", "POST", appsPath, `{"name":"api"}`)
	a.want(200, "owner", "PATCH", appsPath+"/api/variables", `{"set":[{"name":"OTHER","value":"x","secret":false,"build":true}]}`)

	w := a.post("variables", a.token(nil), "")
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(w.Body.String(), `"name":"API"`) || strings.Count(w.Body.String(), `"name"`) != 1 {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
	for name, change := range map[string]map[string]any{
		"another branch":   {"ref": "refs/heads/other"},
		"another workflow": {"workflow_ref": "siti/shop/.github/workflows/other.yml@refs/heads/main"},
	} {
		if w := a.post("variables", a.token(change), ""); w.Code != 403 || strings.Contains(w.Body.String(), "example.com") {
			t.Errorf("%s: got %d %s", name, w.Code, w.Body)
		}
	}
	if w := a.post("variables", "x.y.z", ""); w.Code != 401 {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
}
