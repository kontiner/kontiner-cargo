package server

import (
	"net/http"
	"strings"
	"testing"
)

func TestSetCustomDomain(t *testing.T) {
	a := newAppAPI(t)
	path := appsPath + "/web/custom-domain"
	for _, role := range []string{"viewer", "developer"} {
		a.want(403, role, "PUT", path, `{"domain":"shop.example.org"}`)
	}
	for _, body := range []string{`{}`, `{"domain":null}`, `{"domain":"https://shop.example.org"}`} {
		wantError(t, a.call("owner", "PUT", path, body), http.StatusBadRequest, CodeInvalidRequest)
	}
	if b := a.want(200, "owner", "PUT", path, `{"domain":"shop.example.org"}`); !strings.Contains(b, `"customDomain":"shop.example.org"`) {
		t.Errorf("got %s", b)
	}
	a.want(201, "owner", "POST", appsPath, `{"name":"two"}`)
	wantError(t, a.call("owner", "PUT", appsPath+"/two/custom-domain", `{"domain":"shop.example.org"}`), http.StatusConflict, CodeAlreadyExists)
	if b := a.want(200, "owner", "PUT", path, `{"domain":""}`); strings.Contains(b, "customDomain") {
		t.Errorf("not removed: %s", b)
	}
}
