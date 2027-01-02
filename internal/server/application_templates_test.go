package server

import (
	"net/http"
	"strings"
	"testing"
)

func TestInstallApplication(t *testing.T) {
	a := newAppAPI(t)
	if b := a.want(200, "viewer", "GET", "/v1/application-templates", ""); !strings.Contains(b, `"id":"uptime-kuma"`) || strings.Contains(b, "sha256") {
		t.Errorf("got %s", b)
	}
	if b := a.want(200, "viewer", "GET", "/v1/templates", ""); strings.Contains(b, "uptime-kuma") {
		t.Errorf("it is no database: %s", b)
	}
	wantError(t, a.call("owner", "POST", appsPath, `{"name":"watch","template":"nothing"}`), http.StatusBadRequest, CodeInvalidRequest)
	a.want(403, "developer", "POST", appsPath, `{"name":"watch","template":"uptime-kuma"}`)
	if b := a.want(201, "owner", "POST", appsPath, `{"name":"watch","template":"uptime-kuma","public":true}`); !strings.Contains(b, `"template":"uptime-kuma"`) || !strings.Contains(b, `"volumeGiB":5`) || !strings.Contains(b, `"port":3001`) {
		t.Errorf("got %s", b)
	}
	if b := a.want(200, "viewer", "GET", appsPath+"/web", ""); strings.Contains(b, "template") || strings.Contains(b, "volumeGiB") {
		t.Errorf("got %s", b)
	}
	if b := a.want(200, "owner", "PATCH", appsPath+"/watch", `{"volumeGiB":10}`); !strings.Contains(b, `"volumeGiB":10`) || !strings.Contains(b, `"port":3001`) {
		t.Errorf("got %s", b)
	}
	wantError(t, a.call("owner", "PATCH", appsPath+"/watch", `{"volumeGiB":9}`), http.StatusBadRequest, CodeInvalidRequest)
	a.want(202, "owner", "POST", appsPath+"/watch/deployments", `{}`)
}
