package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestRollback(t *testing.T) {
	a := newAppAPI(t)
	path := appsPath + "/web/rollbacks"
	if b := a.want(200, "viewer", "GET", path, ""); !strings.Contains(b, `"deployments":[]`) || !strings.Contains(b, "does not restore the content of databases") {
		t.Errorf("got %s", b)
	}
	var ids []string
	for _, digit := range []string{"a", "b"} {
		var d struct{ ID string }
		b := a.want(202, "owner", "POST", deploymentsPath, `{"image":"example.com/web@sha256:`+strings.Repeat(digit, 64)+`"}`)
		if err := json.Unmarshal([]byte(b), &d); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, d.ID)
	}
	body := `{"deployment":"` + ids[0] + `"}`
	wantError(t, a.call("developer", "POST", path, body), http.StatusConflict, CodeCannotRollBack) // it did not succeed yet
	if _, err := a.db.Exec(t.Context(), "UPDATE operations SET state = 'succeeded', finished_at = now()"); err != nil {
		t.Fatal(err)
	}
	if b := a.want(200, "viewer", "GET", path, ""); !strings.Contains(b, ids[0]) || strings.Contains(b, ids[1]) {
		t.Errorf("got %s", b)
	}
	a.want(403, "viewer", "POST", path, body)
	wantError(t, a.call("developer", "POST", path, `{}`), http.StatusBadRequest, CodeInvalidRequest)
	wantError(t, a.call("developer", "POST", path, `{"deployment":"dep_x"}`), http.StatusNotFound, CodeNotFound)
	first := a.repeat("developer", "k", "POST", path, body)
	again := a.repeat("developer", "k", "POST", path, body)
	if first.Code != 202 || !strings.Contains(first.Body.String(), `"rollbackTo":"`+ids[0]+`"`) ||
		!strings.Contains(first.Body.String(), "does not restore") || first.Body.String() != again.Body.String() {
		t.Errorf("%d %s, then %s", first.Code, first.Body, again.Body)
	}

	auto := appsPath + "/web/automatic-deploys"
	if a.app().AutomaticDeploys {
		t.Error("automatic deploys go on")
	}
	a.want(403, "viewer", "PUT", auto, `{"enabled":true}`)
	a.want(400, "developer", "PUT", auto, `{}`)
	a.want(200, "developer", "PUT", auto, `{"enabled":true}`)
	if !a.app().AutomaticDeploys {
		t.Error("automatic deploys are still off")
	}
}
