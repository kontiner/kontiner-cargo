package server

import (
	"crypto/sha256"
	"net/http"
	"strings"
	"testing"
)

func TestVariables(t *testing.T) {
	a := newAppAPI(t)
	path := appsPath + "/web/variables"
	const value = "hunter2-very-secret"
	body := `{"set":[{"name":"KEY","value":"` + value + `","secret":true},{"name":"LEVEL","value":"info","secret":false}]}`
	a.want(403, "viewer", "PATCH", path, body)
	a.want(403, "viewer", "GET", path, "")
	a.want(202, "owner", "POST", deploymentsPath, `{"image":"`+image+`"}`)
	first := a.repeat("developer", "k", "PATCH", path, body)
	again := a.repeat("developer", "k", "PATCH", path, body)
	if first.Code != 200 || !strings.Contains(first.Body.String(), `"deployment":{"id":"dep_`) || first.Body.String() != again.Body.String() {
		t.Errorf("%d %s, then %s", first.Code, first.Body, again.Body)
	}
	if b := a.want(200, "developer", "GET", path, ""); !strings.Contains(b, `"value":"info"`) || !strings.Contains(b, `"name":"KEY","secret":true,"build":false,"updatedAt"`) {
		t.Errorf("got %s", b)
	}
	w := a.call("owner", "PATCH", path, `{"set":[{"name":"NEW","value":"`+value+`"}]}`)
	wantError(t, w, http.StatusBadRequest, CodeInvalidRequest)

	// The value is nowhere but in Kontiner.
	for _, s := range []string{first.Body.String(), w.Body.String(), a.want(200, "owner", "GET", "/v1/tenants/acme/activity", ""), a.logs.String()} {
		if strings.Contains(s, value) {
			t.Errorf("shows the value: %s", s)
		}
	}
	rows, err := a.db.Query(t.Context(), `SELECT table_name FROM information_schema.tables WHERE table_schema = 'public'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if len(tables) < 8 {
		t.Fatalf("tables: %v", tables)
	}
	for _, name := range tables {
		var n int
		if err := a.db.QueryRow(t.Context(), `SELECT count(*) FROM "`+name+`" t WHERE t::text LIKE '%`+value+`%'`).Scan(&n); err != nil || n != 0 {
			t.Errorf("table %s has the value %d times, %v", name, n, err)
		}
	}
	// Nor can it be guessed from what is stored of the request.
	guess := sha256.Sum256([]byte("PATCH " + path + "\n" + body))
	var n int
	if err := a.db.QueryRow(t.Context(), "SELECT count(*) FROM idempotency_keys WHERE request = $1", guess[:]).Scan(&n); err != nil || n != 0 {
		t.Errorf("the hash of the request can be guessed: %d, %v", n, err)
	}
}
