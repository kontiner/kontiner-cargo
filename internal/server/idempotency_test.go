package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func (a *api) repeat(key, idempotency, method, path, body string) *httptest.ResponseRecorder {
	a.Helper()
	return a.send(key, method, path, body, map[string]string{idempotencyHeader: idempotency})
}

func TestRepeatedRequestIsDoneOnce(t *testing.T) {
	a := newAPI(t)
	const body = `{"name":"shop"}`
	first := a.repeat("owner", "k1", "POST", projectsPath, body)
	again := a.repeat("owner", "k1", "POST", projectsPath, body)
	if first.Code != 201 || again.Code != 201 || first.Body.String() != again.Body.String() {
		t.Errorf("first %d %s, again %d %s", first.Code, first.Body, again.Code, again.Body)
	}
	if first.Header().Get(replayHeader) != "" || again.Header().Get(replayHeader) != "true" {
		t.Error("only the second answer must be marked")
	}
	a.want(204, "owner", "DELETE", projectsPath+"/shop", "")
	if w := a.repeat("owner", "k1", "POST", projectsPath, body); w.Code != 201 {
		t.Errorf("after the delete: %d", w.Code)
	}
	a.want(404, "owner", "GET", projectsPath+"/shop", "") // it was not made again
	if n := len(a.activity("owner", activityPath).Activity); n != 2 {
		t.Errorf("%d entries in the activity log, want 2", n)
	}
	// Without a body in the answer.
	a.want(201, "owner", "POST", projectsPath, `{"name":"old"}`)
	for range 2 {
		if w := a.repeat("owner", "k2", "DELETE", projectsPath+"/old", ""); w.Code != 204 || w.Body.Len() != 0 {
			t.Errorf("delete: %d %s", w.Code, w.Body)
		}
	}
}

func TestIdempotencyKeyForAnotherRequest(t *testing.T) {
	a := newAPI(t)
	a.repeat("owner", "k", "POST", projectsPath, `{"name":"shop"}`)
	wantError(t, a.repeat("owner", "k", "POST", projectsPath, `{"name":"other"}`), http.StatusConflict, CodeIdempotencyKeyReused)
	wantError(t, a.repeat("owner", "k", "DELETE", projectsPath+"/shop", ""), http.StatusConflict, CodeIdempotencyKeyReused)
	// The keys of another API key are separate, also in the same tenant.
	wantError(t, a.repeat("platform", "k", "POST", projectsPath, `{"name":"shop"}`), http.StatusConflict, CodeAlreadyExists)
	for _, key := range []string{"a b", "é", strings.Repeat("x", 129)} {
		wantError(t, a.repeat("owner", key, "POST", projectsPath, `{"name":"x"}`), http.StatusBadRequest, CodeInvalidRequest)
	}
}

func TestFailedRequestCanBeRepeated(t *testing.T) {
	a := newAPI(t)
	const body = `{"name":"production"}`
	wantError(t, a.repeat("owner", "k", "POST", environmentsPath, body), http.StatusNotFound, CodeNotFound)
	a.want(201, "owner", "POST", projectsPath, `{"name":"shop"}`)
	if w := a.repeat("owner", "k", "POST", environmentsPath, body); w.Code != 201 || w.Header().Get(replayHeader) != "" {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
}

func TestRepeatedRequestDoesNotStoreSecrets(t *testing.T) {
	a := newAPI(t)
	const body = `{"name":"ci","role":"developer"}`
	first := a.repeat("owner", "k", "POST", keysPath, body)
	if first.Code != 201 {
		t.Fatalf("got %d", first.Code)
	}
	wantError(t, a.repeat("owner", "k", "POST", keysPath, body), http.StatusConflict, CodeAlreadyDone)
	var row string
	if err := a.db.QueryRow(context.Background(), "SELECT idempotency_keys::text FROM idempotency_keys").Scan(&row); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(row, "kcargo_") {
		t.Error("the secret is stored")
	}
	if b := a.want(200, "owner", "GET", keysPath, ""); strings.Count(b, `"ci"`) != 1 {
		t.Errorf("keys: %s", b)
	}
}

func TestSameRequestAtTheSameTime(t *testing.T) {
	a := newAPI(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if w := a.repeat("owner", "k", "POST", projectsPath, `{"name":"shop"}`); w.Code != 201 {
				t.Errorf("got %d %s", w.Code, w.Body)
			}
		})
	}
	wg.Wait()
	if n := len(a.activity("owner", activityPath).Activity); n != 1 {
		t.Errorf("done %d times", n)
	}
}

func TestIdempotencyKeysExpire(t *testing.T) {
	a := newAPI(t)
	a.repeat("owner", "k", "POST", projectsPath, `{"name":"shop"}`)
	if _, err := a.db.Exec(context.Background(), "UPDATE idempotency_keys SET created_at = now() - interval '25 hours'"); err != nil {
		t.Fatal(err)
	}
	wantError(t, a.repeat("owner", "k", "POST", projectsPath, `{"name":"shop"}`), http.StatusConflict, CodeAlreadyExists)
}
