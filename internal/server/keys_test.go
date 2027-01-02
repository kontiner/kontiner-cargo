package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kontiner/kontiner-cargo/internal/auth"
	"github.com/kontiner/kontiner-cargo/internal/database"
	"github.com/kontiner/kontiner-cargo/internal/database/dbtest"
	"github.com/kontiner/kontiner-cargo/internal/kontiner/kontinertest"
	"github.com/kontiner/kontiner-cargo/internal/link"
	"github.com/kontiner/kontiner-cargo/internal/seal"
	"github.com/kontiner/kontiner-cargo/internal/tenant"
)

// api is a server with the tenants acme and other, and a key of each role.
type api struct {
	*testing.T
	s       *Server
	db      *pgxpool.Pool
	keys    map[string]string // such as "platform", "owner", or "other-owner"
	logs    *bytes.Buffer
	all     *kontinertest.Cluster
	cluster *kontinertest.Fake // the tenant acme in it
}

func newAPI(t *testing.T) *api {
	t.Parallel() // each has its own database
	ctx := context.Background()
	db, err := database.Open(ctx, dbtest.URL(t), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	for _, name := range []string{"acme", "other"} {
		if _, err := tenant.Create(ctx, db, name, ""); err != nil {
			t.Fatal(err)
		}
	}
	keys := auth.NewKeys(db)
	a := &api{T: t, db: db, keys: map[string]string{}, logs: &bytes.Buffer{}, all: kontinertest.NewCluster()}
	a.cluster = a.all.Of("acme")
	cluster := link.New(a.all)
	for _, name := range []string{"acme", "other"} {
		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { _, err := cluster.Connect(ctx, tx, name, false, nil); return err }); err != nil {
			t.Fatal(err)
		}
	}
	a.s = New(slog.New(slog.NewJSONHandler(a.logs, nil)), db, cluster, nil, nil, nil)
	key, err := seal.New("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatal(err)
	}
	a.s.UseKey(key)
	for name, k := range map[string]struct {
		tenant string
		role   auth.Role
	}{
		"platform": {"", auth.Platform}, "owner": {"acme", auth.Owner}, "developer": {"acme", auth.Developer},
		"viewer": {"acme", auth.Viewer}, "other-owner": {"other", auth.Owner},
	} {
		_, secret, err := keys.Create(ctx, k.tenant, k.role, name, nil)
		if err != nil {
			t.Fatal(err)
		}
		a.keys[name] = secret
	}
	return a
}

// call sends a request with a key by its name in a.keys, or else as it is.
func (a *api) call(key, method, path, body string) *httptest.ResponseRecorder {
	a.Helper()
	return a.send(key, method, path, body, nil)
}

// send is call with more headers. It also compares the request and the answer
// with the OpenAPI description.
func (a *api) send(key, method, path, body string, header map[string]string) *httptest.ResponseRecorder {
	a.Helper()
	if k, ok := a.keys[key]; ok {
		key = k
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	a.s.ServeHTTP(w, r)
	checkDescribed(a.T, r, body, w)
	return w
}

type madeKey struct{ ID, Secret, Role, Tenant string }

func (a *api) make(key, body string) madeKey {
	a.Helper()
	w := a.call(key, "POST", "/v1/tenants/acme/keys", body)
	if w.Code != http.StatusCreated {
		a.Fatalf("got %d %s", w.Code, w.Body)
	}
	var k madeKey
	if err := json.Unmarshal(w.Body.Bytes(), &k); err != nil {
		a.Fatal(err)
	}
	return k
}

const keysPath = "/v1/tenants/acme/keys"

func TestKeyIsNeeded(t *testing.T) {
	a := newAPI(t)
	for _, key := range []string{"", "wrong", "kcargo_WRONG", a.keys["owner"] + "x"} {
		w := a.call(key, "GET", keysPath, "")
		wantError(t, w, http.StatusUnauthorized, CodeUnauthorized)
		if w.Header().Get("WWW-Authenticate") == "" {
			t.Error("no WWW-Authenticate")
		}
	}
}

func TestWhoMayManageKeys(t *testing.T) {
	a := newAPI(t)
	for _, key := range []string{"platform", "owner"} {
		if w := a.call(key, "GET", keysPath, ""); w.Code != http.StatusOK {
			t.Errorf("%s: %d", key, w.Code)
		}
	}
	for _, key := range []string{"developer", "viewer"} {
		wantError(t, a.call(key, "GET", keysPath, ""), http.StatusForbidden, CodeForbidden)
		wantError(t, a.call(key, "POST", keysPath, `{"name":"x","role":"owner"}`), http.StatusForbidden, CodeForbidden)
	}
}

// Another tenant looks the same as one that does not exist.
func TestTenantsAreKeptApart(t *testing.T) {
	a := newAPI(t)
	made := a.make("owner", `{"name":"ci","role":"developer"}`)
	for _, c := range []struct{ key, method, path string }{
		{"other-owner", "GET", keysPath},
		{"other-owner", "POST", keysPath},
		{"other-owner", "DELETE", keysPath + "/" + made.ID},
		{"other-owner", "DELETE", "/v1/tenants/other/keys/" + made.ID},
		{"platform", "DELETE", "/v1/tenants/other/keys/" + made.ID},
		{"other-owner", "GET", "/v1/tenants/missing/keys"},
		{"platform", "GET", "/v1/tenants/missing/keys"},
		{"platform", "GET", "/v1/tenants/a%00b/keys"},
		{"owner", "DELETE", keysPath + "/key_missing"},
		{"owner", "DELETE", keysPath + "/a%00b"},
	} {
		w := a.call(c.key, c.method, c.path, `{"name":"x","role":"viewer"}`)
		wantError(t, w, http.StatusNotFound, CodeNotFound)
	}
	if w := a.call("other-owner", "GET", "/v1/tenants/other/keys", ""); strings.Contains(w.Body.String(), made.ID) {
		t.Error("the list shows a key of another tenant")
	}
	if w := a.call(made.Secret, "GET", keysPath, ""); w.Code != http.StatusForbidden {
		t.Errorf("the key does not work any more: %d", w.Code)
	}
}

func TestMadeKeyWorksUntilRevoked(t *testing.T) {
	a := newAPI(t)
	k := a.make("platform", `{"name":"second owner","role":"owner"}`)
	if k.Tenant != "acme" || k.Role != "owner" {
		t.Errorf("got %+v", k)
	}
	if w := a.call(k.Secret, "GET", keysPath, ""); w.Code != http.StatusOK {
		t.Fatalf("got %d", w.Code)
	}
	for range 2 {
		if w := a.call("owner", "DELETE", keysPath+"/"+k.ID, ""); w.Code != http.StatusNoContent {
			t.Fatalf("revoke: %d %s", w.Code, w.Body)
		}
	}
	wantError(t, a.call(k.Secret, "GET", keysPath, ""), http.StatusUnauthorized, CodeUnauthorized)
	if w := a.call("owner", "GET", keysPath, ""); strings.Count(w.Body.String(), `"revokedAt"`) != 1 {
		t.Errorf("the list does not show one revoked key: %s", w.Body)
	}
}

func TestExpiredKey(t *testing.T) {
	a := newAPI(t)
	k := a.make("owner", `{"name":"short","role":"owner","expiresAt":"`+time.Now().Add(time.Hour).Format(time.RFC3339)+`"}`)
	if w := a.call(k.Secret, "GET", keysPath, ""); w.Code != http.StatusOK {
		t.Fatalf("got %d", w.Code)
	}
	if _, err := a.db.Exec(context.Background(), "UPDATE api_keys SET expires_at = now() WHERE id = $1", k.ID); err != nil {
		t.Fatal(err)
	}
	wantError(t, a.call(k.Secret, "GET", keysPath, ""), http.StatusUnauthorized, CodeUnauthorized)
	if w := a.call("owner", "GET", keysPath, ""); strings.Count(w.Body.String(), `"expiresAt"`) != 1 {
		t.Errorf("the list does not show one key that expired: %s", w.Body)
	}
}

func TestSecretIsShownOnceAndNotStored(t *testing.T) {
	a := newAPI(t)
	k := a.make("owner", `{"name":"ci","role":"developer"}`)
	if w := a.call("owner", "GET", keysPath, ""); !strings.Contains(w.Body.String(), k.ID) || strings.Contains(w.Body.String(), k.Secret) {
		t.Errorf("list: %s", w.Body)
	}
	var row string
	if err := a.db.QueryRow(context.Background(), "SELECT api_keys::text FROM api_keys WHERE id = $1", k.ID).Scan(&row); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(row, k.Secret) || strings.Contains(a.logs.String(), k.Secret) {
		t.Error("the secret is stored or logged")
	}
}

func TestWrongInput(t *testing.T) {
	a := newAPI(t)
	for _, body := range []string{
		``, `[]`, `{"name":"x","role":"viewer"} {}`,
		`{"name":"x","role":"viewer","rol":"owner"}`,
		`{"name":"x"}`, `{"name":"x","role":"admin"}`, `{"name":"x","role":"platform"}`,
		`{"name":" ","role":"viewer"}`, `{"name":"a\u0000b","role":"viewer"}`,
		`{"name":"` + strings.Repeat("x", 101) + `","role":"viewer"}`,
		`{"name":"x","role":"viewer","expiresAt":"2020-01-01T00:00:00Z"}`,
	} {
		w := a.call("platform", "POST", keysPath, body)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%.60s: got %d %s", body, w.Code, w.Body)
			continue
		}
		wantError(t, w, http.StatusBadRequest, CodeInvalidRequest)
	}
}
