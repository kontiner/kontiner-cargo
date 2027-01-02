package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/savana-id/kontiner/sdk"

	"github.com/kontiner/kontiner-cargo/internal/application"
)

const (
	image           = "registry.example.com/shop/web:1@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	appsPath        = environmentsPath + "/production/applications"
	deploymentsPath = appsPath + "/web/deployments"
)

func newAppAPI(t *testing.T) *api {
	a := newAPI(t)
	a.want(201, "owner", "POST", projectsPath, `{"name":"shop"}`)
	a.want(201, "owner", "POST", environmentsPath, `{"name":"production"}`)
	a.want(201, "owner", "POST", appsPath, `{"name":"web"}`)
	return a
}

func (a *api) app() (app application.Application) {
	a.Helper()
	if err := json.Unmarshal([]byte(a.want(200, "viewer", "GET", appsPath+"/web", "")), &app); err != nil {
		a.Fatal(err)
	}
	return app
}

func TestApplicationSettings(t *testing.T) {
	a := newAppAPI(t)
	if got := a.app().Settings; !reflect.DeepEqual(got, application.Defaults) {
		t.Errorf("defaults: %+v", got)
	}
	a.want(200, "owner", "PATCH", appsPath+"/web", `{"port":3000,"healthPath":"/healthz?full=1"}`)
	want := application.Defaults
	want.Port, want.HealthPath = 3000, "/healthz?full=1"
	if got := a.app().Settings; !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	for _, body := range []string{`{"port":80}`, `{"port":70000}`, `{"healthPath":"healthz"}`, `{"healthPath":"/a b"}`, `{"healthPath":"/a\nb"}`,
		`{"replicas":0}`, `{"replicas":11}`, `{"cpuMillis":1}`, `{"memoryMiB":1}`, `{"storageMiB":1}`, `{"name":"x"}`, `{"port":"3000"}`} {
		wantError(t, a.call("owner", "PATCH", appsPath+"/web", body), http.StatusBadRequest, CodeInvalidRequest)
	}
	if got := a.app().Settings; !reflect.DeepEqual(got, want) {
		t.Errorf("a wrong change was kept: %+v", got)
	}
	wantError(t, a.call("owner", "POST", appsPath, `{"name":"web"}`), http.StatusConflict, CodeAlreadyExists)
	wantError(t, a.call("owner", "POST", environmentsPath+"/missing/applications", `{"name":"x"}`), http.StatusNotFound, CodeNotFound)
	wantError(t, a.call("owner", "GET", environmentsPath+"/missing/applications", ""), http.StatusNotFound, CodeNotFound)
	wantError(t, a.call("owner", "DELETE", environmentsPath+"/production", ""), http.StatusConflict, CodeNotEmpty)
	if b := a.want(200, "viewer", "GET", appsPath, ""); strings.Contains(b, "cargo-") {
		t.Errorf("shows the name of the Box: %s", b)
	}
}

func TestWhoMayDeploy(t *testing.T) {
	a := newAppAPI(t)
	body := `{"image":"` + image + `"}`
	a.want(403, "viewer", "POST", deploymentsPath, body)
	a.want(202, "developer", "POST", deploymentsPath, body)
	// A developer cannot raise the limits, or make or delete applications.
	a.want(403, "developer", "PATCH", appsPath+"/web", `{"memoryMiB":1024}`)
	a.want(403, "developer", "POST", appsPath, `{"name":"x"}`)
	a.want(403, "developer", "DELETE", appsPath+"/web", "")
}

func TestImages(t *testing.T) {
	a := newAppAPI(t)
	digest := image[strings.Index(image, "@"):]
	for _, bad := range []string{"", "nginx" + digest, "example.com/web:1", "example.com/web@sha256:abc", "https://example.com/web" + digest,
		"example.com/we b" + digest, "example.com/web" + digest + "\nreplicas: 9"} {
		body, _ := json.Marshal(map[string]string{"image": bad})
		wantError(t, a.call("owner", "POST", deploymentsPath, string(body)), http.StatusBadRequest, CodeInvalidRequest)
	}
	a.want(202, "owner", "POST", deploymentsPath, `{"image":"example.com:5000/web`+digest+`"}`)
	if b := a.want(202, "owner", "POST", deploymentsPath, `{}`); !strings.Contains(b, "example.com:5000/web") {
		t.Errorf("without an image: %s", b)
	}
}

func TestDeploymentIsStartedOnce(t *testing.T) {
	a := newAppAPI(t)
	body := `{"image":"` + image + `"}`
	first := a.repeat("developer", "k", "POST", deploymentsPath, body)
	again := a.repeat("developer", "k", "POST", deploymentsPath, body)
	if first.Code != 202 || first.Body.String() != again.Body.String() {
		t.Errorf("%d %s, %d %s", first.Code, first.Body, again.Code, again.Body)
	}
	if b := a.want(200, "viewer", "GET", deploymentsPath, ""); strings.Count(b, `"id"`) != 1 {
		t.Errorf("deployments: %s", b)
	}
}

func TestDeploymentPages(t *testing.T) {
	a := newAppAPI(t)
	var ids, got []string
	for range 3 {
		var d struct{ ID string }
		if err := json.Unmarshal([]byte(a.want(202, "owner", "POST", deploymentsPath, `{"image":"`+image+`"}`)), &d); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, d.ID)
		a.want(200, "viewer", "GET", deploymentsPath+"/"+d.ID, "")
	}
	for before := ""; ; {
		var page struct {
			Deployments []struct{ ID string }
			Next        string
		}
		if err := json.Unmarshal([]byte(a.want(200, "viewer", "GET", deploymentsPath+"?limit=2"+before, "")), &page); err != nil {
			t.Fatal(err)
		}
		for _, d := range page.Deployments {
			got = append(got, d.ID)
		}
		if page.Next == "" {
			break
		}
		before = "&before=" + page.Next
	}
	slices.Reverse(got)
	if !slices.Equal(got, ids) {
		t.Errorf("got %v, want %v", got, ids)
	}
	a.want(404, "viewer", "GET", deploymentsPath+"/dep_missing", "")
	a.want(404, "viewer", "GET", deploymentsPath+"/a%00", "")
	a.want(400, "viewer", "GET", deploymentsPath+"?before=x", "")
}

func TestApplicationStatus(t *testing.T) {
	a := newAppAPI(t)
	path := appsPath + "/web/status"
	if b := a.want(200, "viewer", "GET", path, ""); !strings.Contains(b, `"instances":[]`) {
		t.Errorf("not deployed: %s", b)
	}
	var box string
	if err := a.db.QueryRow(t.Context(), "SELECT box FROM applications").Scan(&box); err != nil {
		t.Fatal(err)
	}
	if _, err := a.cluster.Apply(t.Context(), []byte("kind: Box\nmetadata: {name: "+box+"}\n"), sdk.ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	a.cluster.SetInstances(box,
		sdk.Instance{ID: "web-1", Phase: "Ready", Ready: true, Node: "worker-7", IP: "10.9.8.7",
			Usage: &sdk.InstanceUsage{CPUCores: new(0.1234), MemoryBytes: new(uint64(1 << 20)),
				ReceivedBytes: new(uint64(5)), SentBytes: new(uint64(6)), StorageBytes: new(uint64(0))}},
		sdk.Instance{ID: "web-2", Phase: "Ready", Ready: true, Stopping: true, Usage: &sdk.InstanceUsage{}},
		sdk.Instance{ID: "web-3", Phase: "Failed", Reason: "exit code 1"})
	b := a.want(200, "viewer", "GET", path, "")
	if !strings.Contains(b, `"ready":1`) || !strings.Contains(b, "exit code 1") || strings.Contains(b, "worker-7") || strings.Contains(b, "10.9.8.7") {
		t.Errorf("got %s", b)
	}
	if !strings.Contains(b, `"cpuMillis":123,"memoryBytes":1048576,"receivedBytes":5,"sentBytes":6,"storageBytes":0}`) || strings.Count(b, "cpuMillis") != 1 {
		t.Errorf("usage: %s", b)
	}
	a.cluster.Fail(&sdk.TransportError{Err: errors.New("dial 10.0.0.1")})
	w := a.call("viewer", "GET", path, "")
	wantError(t, w, http.StatusServiceUnavailable, CodeKontinerUnavailable)
	if strings.Contains(w.Body.String(), "10.0.0.1") {
		t.Errorf("shows an address: %s", w.Body)
	}
}

func TestWithoutACluster(t *testing.T) {
	a := newAppAPI(t)
	a.s = New(a.s.log, a.db, nil, nil, nil, nil)
	a.want(200, "viewer", "GET", appsPath+"/web", "")
	for _, c := range [][3]string{{"GET", appsPath + "/web/status", ""}, {"DELETE", appsPath + "/web", ""}, {"POST", deploymentsPath, `{"image":"` + image + `"}`}} {
		wantError(t, a.call("owner", c[0], c[1], c[2]), http.StatusServiceUnavailable, CodeKontinerUnavailable)
	}
}

func TestURLOfAnApplication(t *testing.T) {
	a := newAppAPI(t)
	if err := application.SetDomain(t.Context(), a.db, "apps.example.com"); err != nil {
		t.Fatal(err)
	}
	if b := a.want(200, "viewer", "GET", appsPath+"/web", ""); strings.Contains(b, `"url"`) || !strings.Contains(b, `"public":false`) {
		t.Errorf("nobody asked for an address: %s", b)
	}
	// Whoever may only deploy cannot open it to the internet.
	wantError(t, a.call("developer", "PATCH", appsPath+"/web", `{"public":true}`), http.StatusForbidden, CodeForbidden)
	wantError(t, a.call("owner", "PATCH", appsPath+"/web", `{"public":"yes"}`), http.StatusBadRequest, CodeInvalidRequest)
	a.want(200, "owner", "PATCH", appsPath+"/web", `{"public":true}`)
	const want = `"url":"https://shop-web.apps.example.com"`
	for what, b := range map[string]string{
		"get":    a.want(200, "viewer", "GET", appsPath+"/web", ""),
		"list":   a.want(200, "viewer", "GET", appsPath, ""),
		"change": a.want(200, "owner", "PATCH", appsPath+"/web", `{"port":3000}`),
	} {
		if !strings.Contains(b, want) {
			t.Errorf("%s: got %s", what, b)
		}
	}
	if b := a.want(201, "owner", "POST", appsPath, `{"name":"api","public":true}`); !strings.Contains(b, `"url":"https://shop-api.apps.example.com"`) {
		t.Errorf("make: got %s", b)
	}
	if b := a.want(200, "owner", "PATCH", appsPath+"/web", `{"public":false}`); strings.Contains(b, `"url"`) {
		t.Errorf("private: %s", b)
	}
	wantError(t, a.call("owner", "PATCH", appsPath+"/web", `{"url":"https://bank.apps.example.com"}`), http.StatusBadRequest, CodeInvalidRequest)
}

func TestCallersOfAnApplication(t *testing.T) {
	a := newAppAPI(t)
	if b := a.want(200, "viewer", "GET", appsPath+"/web", ""); !strings.Contains(b, `"callers":[]`) || strings.Contains(b, "internalUrl") {
		t.Errorf("nobody may call it: %s", b)
	}
	b := a.want(201, "owner", "POST", appsPath, `{"name":"api","port":3000,"callers":["web"]}`)
	if !strings.Contains(b, `"callers":["web"]`) || !regexp.MustCompile(`"internalUrl":"http://web\.cargo-api-[a-z0-9]+\.kontiner\.internal:3000"`).MatchString(b) {
		t.Errorf("made: %s", b)
	}
	wantError(t, a.call("developer", "PATCH", appsPath+"/api", `{"callers":[]}`), http.StatusForbidden, CodeForbidden)
	for _, body := range []string{`{"callers":["missing"]}`, `{"callers":["api"]}`, `{"callers":["web","web"]}`, `{"callers":["*"]}`, `{"callers":"web"}`, `{"callers":null}`} {
		wantError(t, a.call("owner", "PATCH", appsPath+"/api", body), http.StatusBadRequest, CodeInvalidRequest)
	}
	if b := a.want(200, "owner", "PATCH", appsPath+"/api", `{"port":3001}`); !strings.Contains(b, `"callers":["web"]`) || !strings.Contains(b, `internal:3001"`) {
		t.Errorf("another setting: %s", b)
	}
	if b := a.want(200, "owner", "PATCH", appsPath+"/api", `{"callers":[]}`); !strings.Contains(b, `"callers":[]`) || strings.Contains(b, "internalUrl") {
		t.Errorf("none any more: %s", b)
	}
}
