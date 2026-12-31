package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/savana-id/kontiner-cargo/internal/activity"
)

type activityPage struct {
	Activity []activity.Entry
	Next     int64
}

func (a *api) activity(key, path string) activityPage {
	a.Helper()
	w := a.call(key, "GET", path, "")
	if w.Code != http.StatusOK {
		a.Fatalf("got %d %s", w.Code, w.Body)
	}
	var p activityPage
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		a.Fatal(err)
	}
	return p
}

const activityPath = "/v1/tenants/acme/activity"

func (a *api) asUser(user, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", keysPath, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+a.keys["platform"])
	r.Header.Set(userHeader, user)
	w := httptest.NewRecorder()
	a.s.ServeHTTP(w, r)
	return w
}

func TestChangesAreLogged(t *testing.T) {
	a := newAPI(t)
	w := a.asUser("Siti Rahayu é", `{"name":"ci","role":"developer"}`)
	var made madeKey
	if err := json.Unmarshal(w.Body.Bytes(), &made); err != nil || made.ID == "" {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	a.call("owner", "DELETE", keysPath+"/"+made.ID, "")

	got := a.activity("owner", activityPath).Activity
	if len(got) != 2 {
		t.Fatalf("%d entries, want 2: %+v", len(got), got)
	}
	revoke, create := got[0], got[1]
	if create.Action != "key.create" || create.Target != made.ID || create.Tenant != "acme" ||
		create.User != "Siti Rahayu é" || create.Key == nil || create.Key.Role != "platform" ||
		create.RequestID != w.Header().Get(requestIDHeader) || create.At.IsZero() {
		t.Errorf("create: %+v %+v", create, create.Key)
	}
	if revoke.Action != "key.revoke" || revoke.Target != made.ID || revoke.User != "" ||
		revoke.Key == nil || revoke.Key.Name != "owner" {
		t.Errorf("revoke: %+v %+v", revoke, revoke.Key)
	}
}

func TestRefusedAndFailedChangesAreNotLogged(t *testing.T) {
	a := newAPI(t)
	a.call("viewer", "POST", keysPath, `{"name":"x","role":"viewer"}`)
	a.call("owner", "POST", keysPath, `{"name":"x","role":"admin"}`)
	a.call("owner", "DELETE", keysPath+"/key_missing", "")
	if got := a.activity("owner", activityPath).Activity; len(got) != 0 {
		t.Errorf("got %+v", got)
	}
}

// A change that cannot be logged must not happen.
func TestNoChangeWithoutLog(t *testing.T) {
	a := newAPI(t)
	if _, err := a.db.Exec(context.Background(), "ALTER TABLE activity RENAME TO gone"); err != nil {
		t.Fatal(err)
	}
	w := a.call("owner", "POST", keysPath, `{"name":"unlogged","role":"viewer"}`)
	wantError(t, w, http.StatusInternalServerError, CodeInternal)
	if w := a.call("owner", "GET", keysPath, ""); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "unlogged") {
		t.Errorf("the key was made: %d %s", w.Code, w.Body)
	}
}

func TestWhoMayReadActivity(t *testing.T) {
	a := newAPI(t)
	a.make("owner", `{"name":"x","role":"viewer"}`)
	if n := len(a.activity("platform", activityPath).Activity); n != 1 {
		t.Errorf("platform: %d entries", n)
	}
	if n := len(a.activity("other-owner", "/v1/tenants/other/activity").Activity); n != 0 {
		t.Errorf("another tenant sees %d entries", n)
	}
	if n := len(a.activity("platform", "/v1/activity").Activity); n != 1 {
		t.Errorf("all: %d entries", n)
	}
	wantError(t, a.call("other-owner", "GET", activityPath, ""), http.StatusNotFound, CodeNotFound)
	wantError(t, a.call("developer", "GET", activityPath, ""), http.StatusForbidden, CodeForbidden)
	wantError(t, a.call("owner", "GET", "/v1/activity", ""), http.StatusForbidden, CodeForbidden)
}

func TestActivityPages(t *testing.T) {
	a := newAPI(t)
	for range 5 {
		a.make("owner", `{"name":"x","role":"viewer"}`)
	}
	seen := map[int64]bool{}
	pages, before := 0, ""
	for {
		p := a.activity("owner", activityPath+"?limit=2"+before)
		pages++
		for _, e := range p.Activity {
			seen[e.ID] = true
		}
		if p.Next == 0 {
			break
		}
		before = fmt.Sprintf("&before=%d", p.Next)
	}
	if pages != 3 || len(seen) != 5 {
		t.Errorf("%d pages with %d entries, want 3 with 5", pages, len(seen))
	}
	for _, q := range []string{"limit=0", "limit=201", "limit=x", "before=-1"} {
		wantError(t, a.call("owner", "GET", activityPath+"?"+q, ""), http.StatusBadRequest, CodeInvalidRequest)
	}
}

func TestWrongUserName(t *testing.T) {
	a := newAPI(t)
	for _, user := range []string{"a\x00b", "\xff", strings.Repeat("x", 201)} {
		wantError(t, a.asUser(user, `{"name":"x","role":"viewer"}`), http.StatusBadRequest, CodeInvalidRequest)
	}
}
