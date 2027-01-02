package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/kontiner/kontiner-cargo/internal/application"
)

func TestChangeSubdomain(t *testing.T) {
	a := newAppAPI(t)
	if err := application.SetDomain(t.Context(), a.db, "apps.example.com"); err != nil {
		t.Fatal(err)
	}
	a.want(200, "owner", "PATCH", appsPath+"/web", `{"public":true}`)
	path := appsPath + "/web/subdomain"
	for _, role := range []string{"viewer", "developer"} {
		a.want(403, role, "PUT", path, `{"subdomain":"my-shop"}`)
	}
	for _, body := range []string{`{}`, `{"subdomain":"www"}`, `{"subdomain":"a.b"}`} {
		wantError(t, a.call("owner", "PUT", path, body), http.StatusBadRequest, CodeInvalidRequest)
	}
	if b := a.want(200, "owner", "PUT", path, `{"subdomain":"my-shop"}`); !strings.Contains(b, `"url":"https://my-shop.apps.example.com"`) {
		t.Errorf("got %s", b)
	}
	a.want(201, "owner", "POST", appsPath, `{"name":"two","public":true}`)
	wantError(t, a.call("owner", "PUT", appsPath+"/two/subdomain", `{"subdomain":"my-shop"}`), http.StatusConflict, CodeAlreadyExists)
}
