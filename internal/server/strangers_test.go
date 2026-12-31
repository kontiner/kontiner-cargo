package server

import (
	"net/http"
	"testing"
)

// Anybody with an account on GitHub can get a valid token. Without an
// application here it must not cost one of the requests that GitHub allows
// this App in an hour.
func TestStrangersDoNotCostRequestsToGitHub(t *testing.T) {
	a := newRegistryAPI(t)
	stranger := a.gh.Token(t, cargoURL, "eve/x", 999, nil)
	a.gh.App.API = "http://127.0.0.1:1"
	for _, path := range []string{"variables", "login", ""} {
		wantError(t, a.post(path, stranger, `{"digest":"sha256:0000000000000000000000000000000000000000000000000000000000000000"}`), http.StatusForbidden, CodeForbidden)
	}
}
