package server

import (
	"net/http"
	"strings"
	"testing"
)

func TestDatabases(t *testing.T) {
	a := newAppAPI(t)
	path := environmentsPath + "/production/databases"
	body := `{"name":"main","application":"web"}`
	a.want(403, "developer", "POST", path, body)
	first := a.repeat("owner", "k", "POST", path, body)
	again := a.repeat("owner", "k", "POST", path, body)
	if first.Code != 202 || first.Body.String() != again.Body.String() || !strings.Contains(first.Body.String(), `"storageGiB":10`) ||
		!strings.Contains(first.Body.String(), `"variable":"DATABASE_URL","connected":false`) {
		t.Errorf("%d %s, then %s", first.Code, first.Body, again.Body)
	}
	wantError(t, a.call("owner", "POST", path, body), http.StatusBadRequest, CodeInvalidRequest) // the variable is taken
	wantError(t, a.call("owner", "POST", path, `{"name":"main","application":"web","variable":"OTHER"}`), http.StatusConflict, CodeAlreadyExists)
	if b := a.want(200, "viewer", "GET", path, ""); !strings.Contains(b, `"name":"main"`) || strings.Contains(b, "cargo-") {
		t.Errorf("got %s", b)
	}
	a.want(200, "viewer", "GET", path+"/main", "")
	a.want(404, "viewer", "GET", path+"/other", "")
	a.want(404, "viewer", "GET", environmentsPath+"/missing/databases", "")
	a.want(403, "developer", "PATCH", path+"/main", `{"storageGiB":20}`)
	if b := a.want(202, "owner", "PATCH", path+"/main", `{"storageGiB":20}`); !strings.Contains(b, `"storageGiB":20,"memoryMiB":512`) {
		t.Errorf("got %s", b)
	}
	a.want(400, "owner", "PATCH", path+"/main", `{"storageGiB":10}`)
	wantError(t, a.call("owner", "DELETE", appsPath+"/web", ""), http.StatusConflict, CodeNotEmpty)
	a.want(202, "owner", "DELETE", path+"/main", "")
	wantError(t, a.call("owner", "DELETE", path+"/main", ""), http.StatusConflict, CodeBeingDeleted)
	wantError(t, a.call("owner", "PATCH", path+"/main", `{}`), http.StatusConflict, CodeBeingDeleted)

	// The password is nowhere but in Kontiner.
	n := 0
	if err := a.db.QueryRow(t.Context(), `SELECT count(*) FROM (SELECT d::text AS row FROM databases d UNION ALL SELECT o::text FROM operations o
		UNION ALL SELECT i::text FROM idempotency_keys i) x WHERE row LIKE '%postgresql://%'`).Scan(&n); err != nil || n != 0 || strings.Contains(a.logs.String(), "postgresql://") {
		t.Errorf("%d rows with a connection string, %v", n, err)
	}
}
