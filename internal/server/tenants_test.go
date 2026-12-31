package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/savana-id/kontiner/sdk"

	"github.com/savana-id/kontiner-cargo/internal/auth"
)

// want sends a request and checks the status.
func (a *api) want(status int, key, method, path, body string) string {
	a.Helper()
	w := a.call(key, method, path, body)
	if w.Code != status {
		a.Fatalf("%s %s %s: got %d %s, want %d", key, method, path, w.Code, w.Body, status)
	}
	return w.Body.String()
}

const (
	projectsPath     = "/v1/tenants/acme/projects"
	environmentsPath = projectsPath + "/shop/environments"
)

// Each tenant is one in Kontiner too.
func TestTenantInKontiner(t *testing.T) {
	a := newAPI(t)
	const make = "/v1/tenants"
	a.all.Of("toko").Fail(&sdk.TransportError{Err: errors.New("no route")})
	wantError(t, a.call("platform", "POST", make, `{"name":"toko"}`), http.StatusServiceUnavailable, CodeKontinerUnavailable)
	a.want(404, "platform", "GET", make+"/toko", "") // so it can be tried again
	a.all.Of("toko").Fail(nil)
	a.want(201, "platform", "POST", make, `{"name":"toko"}`)
	if !a.all.Of("toko").Made() || a.all.Of("warung").Made() {
		t.Error("the tenant is not in Kontiner, or another one is")
	}

	// Someone uses Kontiner without Kontiner Cargo.
	if _, err := a.all.Of("warung").Apply(t.Context(), []byte("kind: Box\nmetadata: {name: x}\n"), sdk.ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	wantError(t, a.call("platform", "POST", make, `{"name":"warung"}`), http.StatusConflict, CodeAlreadyExists)
	a.want(404, "platform", "GET", make+"/warung", "")

	// Kontiner has no such names.
	for _, name := range []string{"a--b", "default"} {
		wantError(t, a.call("platform", "POST", make, `{"name":"`+name+`"}`), http.StatusBadRequest, CodeInvalidRequest)
	}

	// Without a cluster there is nothing to make.
	a.s.cluster = nil
	a.want(201, "platform", "POST", make, `{"name":"later"}`)
}

func TestFromTenantToEnvironment(t *testing.T) {
	a := newAPI(t)
	a.want(201, "platform", "POST", "/v1/tenants", `{"name":"toko","displayName":"Toko Budi"}`)
	if b := a.want(200, "platform", "PATCH", "/v1/tenants/toko", `{"displayName":"Toko Siti"}`); !strings.Contains(b, "Toko Siti") {
		t.Errorf("tenant: %s", b)
	}
	var key madeKey
	if err := json.Unmarshal([]byte(a.want(201, "platform", "POST", "/v1/tenants/toko/keys", `{"name":"x","role":"owner"}`)), &key); err != nil {
		t.Fatal(err)
	}
	owner := key.Secret
	a.want(200, owner, "GET", "/v1/tenants/toko", "")
	a.want(201, owner, "POST", "/v1/tenants/toko/projects", `{"name":"shop"}`)
	a.want(200, owner, "PATCH", "/v1/tenants/toko/projects/shop", `{"displayName":"Shop"}`)
	if b := a.want(200, owner, "GET", "/v1/tenants/toko/projects/shop", ""); !strings.Contains(b, `"Shop"`) {
		t.Errorf("project: %s", b)
	}
	const envs = "/v1/tenants/toko/projects/shop/environments"
	if b := a.want(200, owner, "GET", envs, ""); !strings.Contains(b, "[]") {
		t.Errorf("no environments: %s", b)
	}
	a.want(201, owner, "POST", envs, `{"name":"staging"}`)
	a.want(201, owner, "POST", envs, `{"name":"production"}`)
	a.want(200, owner, "GET", envs+"/production", "")
	if b := a.want(200, owner, "GET", envs, ""); strings.Index(b, "production") > strings.Index(b, "staging") {
		t.Errorf("environments are not sorted: %s", b)
	}

	// Nothing takes its content with it.
	for _, path := range []string{"/v1/tenants/toko?deleteImages=true", "/v1/tenants/toko/projects/shop"} {
		wantError(t, a.call("platform", "DELETE", path, ""), http.StatusConflict, CodeNotEmpty)
	}
	a.want(200, owner, "GET", "/v1/tenants/toko", "") // the keys are still there
	a.want(204, owner, "DELETE", envs+"/staging", "")
	a.want(204, owner, "DELETE", envs+"/production", "")
	a.want(204, owner, "DELETE", "/v1/tenants/toko/projects/shop", "")
	// Whoever deletes it must know that this deletes the images.
	for _, query := range []string{"", "?deleteImages=false", "?deleteImages", "?deleteimages=true"} {
		w := a.call("platform", "DELETE", "/v1/tenants/toko"+query, "")
		if wantError(t, w, http.StatusBadRequest, CodeInvalidRequest); !strings.Contains(w.Body.String(), "images") {
			t.Errorf("got %s", w.Body)
		}
	}
	a.want(200, owner, "GET", "/v1/tenants/toko", "")
	a.want(404, "platform", "GET", "/v1/deleted-tenants/toko", "") // it is not deleted
	// This one never had an image.
	if b := a.want(202, "platform", "DELETE", "/v1/tenants/toko?deleteImages=true", ""); !strings.Contains(b, `"name":"toko"`) || !strings.Contains(b, `"images":"deleted"`) {
		t.Errorf("got %s", b)
	}
	a.want(200, "platform", "GET", "/v1/deleted-tenants/toko", "")
	a.want(404, "platform", "GET", "/v1/deleted-tenants/never", "")
	a.want(404, "platform", "GET", "/v1/deleted-tenants/A_B", "")
	a.want(403, "owner", "GET", "/v1/deleted-tenants/toko", "")

	a.want(401, owner, "GET", "/v1/tenants/toko", "")
	a.want(404, "platform", "GET", "/v1/tenants/toko", "")
	wantError(t, a.call("platform", "POST", "/v1/tenants", `{"name":"toko"}`), http.StatusConflict, CodeAlreadyExists)

	var actions []string
	for _, e := range a.activity("platform", "/v1/activity").Activity {
		if e.Tenant != "toko" {
			t.Errorf("%s has the tenant %q", e.Action, e.Tenant)
		}
		actions = append(actions, e.Action+" "+e.Target)
	}
	slices.Reverse(actions)
	want := []string{"tenant.create toko", "tenant.update toko", "key.create " + key.ID, "project.create shop", "project.update shop",
		"environment.create shop/staging", "environment.create shop/production", "environment.delete shop/staging",
		"environment.delete shop/production", "project.delete shop", "tenant.delete toko"}
	if !slices.Equal(actions, want) {
		t.Errorf("activity:\ngot  %q\nwant %q", actions, want)
	}
}

// This goes over all routes, so it also covers the ones that are added later.
func TestNoRouteLetsAnotherTenantIn(t *testing.T) {
	a := newAPI(t)
	a.want(201, "owner", "POST", projectsPath, `{"name":"shop"}`)
	a.want(201, "owner", "POST", environmentsPath, `{"name":"production"}`)
	a.want(201, "owner", "POST", environmentsPath+"/production/applications", `{"name":"web"}`)
	var dep struct{ ID string }
	if err := json.Unmarshal([]byte(a.want(202, "owner", "POST", environmentsPath+"/production/applications/web/deployments", `{"image":"`+image+`"}`)), &dep); err != nil {
		t.Fatal(err)
	}
	a.want(202, "owner", "POST", environmentsPath+"/production/databases", `{"name":"main","application":"web"}`)
	made := a.make("owner", `{"name":"x","role":"viewer"}`)
	path := strings.NewReplacer("{tenant}", "acme", "{project}", "shop", "{environment}", "production", "{key}", made.ID, "{application}", "web", "{database}", "main", "{deployment}", dep.ID, "{installation}", "1", "{operation}", a.operation("acme", "x").ID)
	before := a.activity("platform", "/v1/activity").Activity[0].ID
	n := 0
	for pattern, action := range a.s.routes {
		method, p, _ := strings.Cut(pattern, " ")
		if !strings.Contains(p, "{tenant}") {
			continue
		}
		n++
		if p = path.Replace(p); strings.Contains(p, "{") {
			t.Errorf("%s: add its last part to this test", pattern)
			continue
		}
		want := http.StatusNotFound
		if !auth.Owner.May(action) {
			want = http.StatusForbidden
		}
		for _, body := range []string{"", `{"name":"evil"}`, `{"displayName":"evil"}`} {
			if w := a.call("other-owner", method, p, body); w.Code != want {
				t.Errorf("%s: got %d %s, want %d", pattern, w.Code, w.Body, want)
			}
		}
	}
	if n < 15 {
		t.Errorf("only %d routes were tried", n)
	}
	if after := a.activity("platform", "/v1/activity").Activity[0].ID; after != before {
		t.Error("something was changed")
	}
}

func TestSameNamesInTwoTenants(t *testing.T) {
	a := newAPI(t)
	a.want(201, "owner", "POST", projectsPath, `{"name":"shop","displayName":"of acme"}`)
	a.want(201, "other-owner", "POST", "/v1/tenants/other/projects", `{"name":"shop","displayName":"of other"}`)
	a.want(204, "other-owner", "DELETE", "/v1/tenants/other/projects/shop", "")
	if b := a.want(200, "owner", "GET", projectsPath, ""); !strings.Contains(b, "of acme") || strings.Contains(b, "of other") {
		t.Errorf("projects of acme: %s", b)
	}
}

func TestWhoMayChangeProjects(t *testing.T) {
	a := newAPI(t)
	a.want(201, "owner", "POST", projectsPath, `{"name":"shop"}`)
	for _, key := range []string{"developer", "viewer"} {
		a.want(200, key, "GET", projectsPath, "")
		a.want(200, key, "GET", "/v1/tenants/acme", "")
		a.want(403, key, "POST", projectsPath, `{"name":"x"}`)
		a.want(403, key, "DELETE", projectsPath+"/shop", "")
		a.want(403, key, "POST", environmentsPath, `{"name":"x"}`)
	}
	for _, key := range []string{"owner", "developer", "viewer"} {
		a.want(403, key, "GET", "/v1/tenants", "")
		a.want(403, key, "POST", "/v1/tenants", `{"name":"x"}`)
		a.want(403, key, "DELETE", "/v1/tenants/acme", "")
	}
}

func TestNamesOfTenantsAndProjects(t *testing.T) {
	a := newAPI(t)
	for _, name := range []string{"", "-a", "a-", "A", "a_b", "a.b", "a b", "é", strings.Repeat("a", 31)} {
		body, _ := json.Marshal(map[string]string{"name": name})
		for _, path := range []string{"/v1/tenants", projectsPath} {
			wantError(t, a.call("platform", "POST", path, string(body)), http.StatusBadRequest, CodeInvalidRequest)
		}
	}
	wantError(t, a.call("platform", "POST", "/v1/tenants", `{"name":"default"}`), http.StatusBadRequest, CodeInvalidRequest)
	a.want(201, "platform", "POST", "/v1/tenants", `{"name":"`+strings.Repeat("a", 30)+`"}`)

	a.want(201, "owner", "POST", projectsPath, `{"name":"shop"}`)
	wantError(t, a.call("owner", "POST", projectsPath, `{"name":"shop"}`), http.StatusConflict, CodeAlreadyExists)
	wantError(t, a.call("platform", "POST", "/v1/tenants", `{"name":"acme"}`), http.StatusConflict, CodeAlreadyExists)
	for _, body := range []string{`{}`, `{"displayName":null}`, `{"name":"new"}`, `{"displayName":"a\nb"}`} {
		wantError(t, a.call("owner", "PATCH", projectsPath+"/shop", body), http.StatusBadRequest, CodeInvalidRequest)
	}
	for _, path := range []string{"/missing", "/a%00b", "/missing/environments", "/shop/environments/missing", "/shop/environments/a%00b"} {
		wantError(t, a.call("owner", "GET", projectsPath+path, ""), http.StatusNotFound, CodeNotFound)
	}
	wantError(t, a.call("owner", "POST", projectsPath+"/missing/environments", `{"name":"x"}`), http.StatusNotFound, CodeNotFound)
}

func TestTenantPages(t *testing.T) {
	a := newAPI(t)
	for _, name := range []string{"a-b", "ab", "zoo"} {
		a.want(201, "platform", "POST", "/v1/tenants", `{"name":"`+name+`"}`)
	}
	var names []string
	for after := ""; ; {
		var page struct {
			Tenants []struct{ Name string }
			Next    string
		}
		if err := json.Unmarshal([]byte(a.want(200, "platform", "GET", "/v1/tenants?limit=2"+after, "")), &page); err != nil {
			t.Fatal(err)
		}
		for _, x := range page.Tenants {
			names = append(names, x.Name)
		}
		if page.Next == "" {
			break
		}
		after = "&after=" + page.Next
	}
	if want := []string{"a-b", "ab", "acme", "other", "zoo"}; !slices.Equal(names, want) {
		t.Errorf("got %v, want %v", names, want)
	}
	a.want(400, "platform", "GET", "/v1/tenants?after=a%00", "")
}

// A tenant that is deleted while something is made in it must leave nothing
// behind, whichever request comes first.
func TestDeleteWhileCreating(t *testing.T) {
	a := newAPI(t)
	for _, name := range []string{"r1", "r2", "r3", "r4", "r5", "r6", "r7", "r8"} {
		path := "/v1/tenants/" + name
		a.want(201, "platform", "POST", "/v1/tenants", `{"name":"`+name+`"}`)
		var wg sync.WaitGroup
		var del, project, key int
		wg.Go(func() { del = a.call("platform", "DELETE", path+"?deleteImages=true", "").Code })
		wg.Go(func() { project = a.call("platform", "POST", path+"/projects", `{"name":"p"}`).Code })
		wg.Go(func() { key = a.call("platform", "POST", path+"/keys", `{"name":"k","role":"owner"}`).Code })
		wg.Wait()
		gone := a.call("platform", "GET", path, "").Code == http.StatusNotFound
		switch {
		case del == 202 && gone && project == 404 && (key == 404 || key == 201):
		case del == 409 && !gone && (project == 201 || key == 201):
		default:
			t.Errorf("delete %d, project %d, key %d, gone %v", del, project, key, gone)
		}
	}
}
