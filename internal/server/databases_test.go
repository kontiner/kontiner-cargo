package server

import (
	"encoding/json"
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
		!strings.Contains(first.Body.String(), `"variable":"DATABASE_URL","variables":["DATABASE_URL","POSTGRES_URL",`) {
		t.Errorf("%d %s, then %s", first.Code, first.Body, again.Body)
	}
	wantError(t, a.call("owner", "POST", path, `{"name":"x","application":"web","variable":"DATABASE_URL"}`), http.StatusBadRequest, CodeInvalidRequest) // the variable is taken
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

	// Only who may manage the project sees the password, and that is logged.
	a.want(403, "developer", "GET", path+"/main/credentials", "")
	a.want(404, "owner", "GET", path+"/other/credentials", "")
	a.want(404, "other-owner", "GET", path+"/main/credentials", "")
	w := a.call("owner", "GET", path+"/main/credentials", "")
	var shown struct {
		Variables []struct {
			Name, Value string
			Secret      bool
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &shown); err != nil || w.Code != 200 || len(shown.Variables) != 7 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d, %v", w.Code, err)
	}
	password := ""
	for _, v := range shown.Variables {
		if v.Name == "POSTGRES_PASSWORD" {
			password = v.Value
		}
	}
	n := 0
	if err := a.db.QueryRow(t.Context(), "SELECT count(*) FROM activity WHERE action = 'database.credentials' AND target LIKE '%main'").Scan(&n); err != nil || n != 1 {
		t.Errorf("%d entries, %v", n, err)
	}

	// The password is readable nowhere but in Kontiner.
	n = 0
	if err := a.db.QueryRow(t.Context(), `SELECT count(*) FROM (SELECT d::text AS row FROM databases d UNION ALL SELECT o::text FROM operations o
		UNION ALL SELECT i::text FROM idempotency_keys i UNION ALL SELECT c::text FROM activity c) x WHERE row LIKE '%postgresql://%' OR row LIKE '%' || $1 || '%'`, password).Scan(&n); err != nil || n != 0 || len(password) < 26 || strings.Contains(a.logs.String(), password) {
		t.Errorf("%d rows with a connection string, %v", n, err)
	}
}
