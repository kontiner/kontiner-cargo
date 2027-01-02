// Package githubtest has a GitHub for tests.
package githubtest

import (
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kontiner/kontiner-cargo/internal/github"
)

const (
	clientID      = "Iv1.test"
	clientSecret  = "client-hunter2"
	webhookSecret = "webhook-hunter2-0123456789"
)

// Installation is one of the App.
type Installation struct {
	Account, Type string // Type is User or Organization
	Suspended     bool
	// Repos has for each repository the users who see it, and whether they
	// administer it.
	Repos []map[string]bool
}

// Fake acts as GitHub, as far as its documentation says. It was never compared
// with the real one.
type Fake struct {
	App *github.App

	mu            sync.Mutex
	key           *rsa.PrivateKey
	codes         map[string]string // the user of each code
	installations map[int64]Installation
	down          bool
	picked        map[string]repository // by name
	keysAsked     int
	files         map[string]string
	writes        int
	protected     bool
	readOnly      bool
	noPulls       bool
	branches      map[string]bool // as owner/name@branch, besides main and release/1.0
	pulls         []Pull
	runs          map[int64]map[string]any
	head          string
}

// The key takes a while to make, so all tests share it.
var key = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) })

// Key returns the private key of the App, as GitHub writes it.
func Key(t *testing.T) []byte {
	t.Helper()
	k, err := key()
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
}

// New starts a GitHub, and an App that uses it.
func New(t *testing.T) *Fake {
	t.Helper()
	pemKey := Key(t)
	k, err := key()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(file, pemKey, 0o600); err != nil {
		t.Fatal(err)
	}
	f := &Fake{key: k, codes: map[string]string{}, installations: map[int64]Installation{}, picked: map[string]repository{}, files: map[string]string{}, branches: map[string]bool{}, runs: map[int64]map[string]any{}, head: strings.Repeat("c", 40)}
	if f.App, err = github.New(github.Settings{Name: "cargo-test", ClientID: clientID, ClientSecret: clientSecret, PrivateKeyFile: file, WebhookSecret: webhookSecret}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /web/login/oauth/access_token", f.exchange)
	mux.HandleFunc("GET /user", f.as(func(user string, _ *http.Request) (any, bool) {
		return map[string]any{"id": number(user), "login": user}, true
	}))
	mux.HandleFunc("GET /user/installations", f.as(f.userInstallations))
	mux.HandleFunc("GET /user/installations/{id}/repositories", f.as(f.userRepos))
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", f.asApp(f.installationToken))
	mux.HandleFunc("GET /installation/repositories", f.repos)
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", f.asApp(f.repoInstallation))
	mux.HandleFunc("GET /repos/{owner}/{repo}", f.repository)
	mux.HandleFunc("/repos/{owner}/{repo}/contents/{path...}", f.contents)
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/runs/{run}", f.run)
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/ref/heads/main", f.ref)
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/ref/heads/release/1.0", f.ref)
	mux.HandleFunc("POST /repos/{owner}/{repo}/git/refs", f.makeBranch)
	mux.HandleFunc("PATCH /repos/{owner}/{repo}/git/refs/heads/{branch...}", f.moveBranch)
	mux.HandleFunc("DELETE /repos/{owner}/{repo}/git/refs/heads/{branch...}", f.deleteBranch)
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls", f.listPulls)
	mux.HandleFunc("POST /repos/{owner}/{repo}/pulls", f.openPull)
	mux.HandleFunc("GET /actions/.well-known/jwks", f.jwks)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.down {
			reply(w, 502, map[string]string{"message": "down"})
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	f.App.API, f.App.Web = server.URL, server.URL+"/web"
	f.App.Actions = server.URL + "/actions"
	return f
}

// Install makes an installation, or replaces it.
func (f *Fake) Install(id int64, i Installation) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.installations[id] = i
}

// Code returns a code as a user gets who comes back. It works once.
func (f *Fake) Code(user string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	code := rand.Text()
	f.codes[code] = user
	return code
}

// Down makes every request fail, until it is called with false.
func (f *Fake) Down(down bool) { f.mu.Lock(); defer f.mu.Unlock(); f.down = down }

// Sign returns the signature of a webhook.
func (f *Fake) Sign(body string) string {
	h := hmac.New(sha256.New, []byte(webhookSecret))
	_, _ = h.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(h.Sum(nil))
}

func number(login string) (n int64) {
	for _, c := range login {
		n = n*31 + int64(c)
	}
	return n
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *Fake) exchange(w http.ResponseWriter, r *http.Request) {
	var in map[string]string
	_ = json.NewDecoder(r.Body).Decode(&in)
	user, ok := f.codes[in["code"]]
	delete(f.codes, in["code"])
	switch {
	case in["client_id"] != clientID || in["client_secret"] != clientSecret:
		reply(w, 200, map[string]string{"error": "incorrect_client_credentials"})
	case !ok:
		reply(w, 200, map[string]string{"error": "bad_verification_code"})
	default:
		reply(w, 200, map[string]string{"access_token": "ghu_" + user, "token_type": "bearer"})
	}
}

// as answers for the user of the token.
func (f *Fake) as(h func(user string, r *http.Request) (any, bool)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ghu_")
		if !ok {
			reply(w, 401, map[string]string{"message": "Bad credentials"})
			return
		}
		v, ok := h(user, r)
		if !ok {
			reply(w, 404, map[string]string{"message": "Not Found"})
			return
		}
		reply(w, 200, v)
	}
}

func page[T any](r *http.Request, all []T) []T {
	size, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	n, _ := strconv.Atoi(r.URL.Query().Get("page"))
	from := min(max(n-1, 0)*size, len(all))
	return append([]T{}, all[from:min(from+size, len(all))]...)
}

func (i Installation) sees(user string) bool {
	if i.Type == "User" && i.Account == user {
		return true
	}
	for _, repo := range i.Repos {
		if _, ok := repo[user]; ok {
			return true
		}
	}
	return false
}

func (f *Fake) userInstallations(user string, r *http.Request) (any, bool) {
	var list []any
	for id, i := range f.installations {
		if !i.sees(user) {
			continue
		}
		var suspended *string
		if i.Suspended {
			suspended = new("2026-12-01T00:00:00Z")
		}
		list = append(list, map[string]any{"id": id, "suspended_at": suspended, "updated_at": "2026-12-01T00:00:00Z",
			"account": map[string]any{"id": number(i.Account), "login": i.Account, "type": i.Type}})
	}
	return map[string]any{"total_count": len(list), "installations": page(r, list)}, true
}

func (f *Fake) userRepos(user string, r *http.Request) (any, bool) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	i, ok := f.installations[id]
	if !ok || !i.sees(user) {
		return nil, false
	}
	var list []any
	for n, repo := range i.Repos {
		if admin, ok := repo[user]; ok {
			list = append(list, map[string]any{"id": n + 1, "permissions": map[string]bool{"admin": admin, "pull": true}})
		}
	}
	return map[string]any{"total_count": len(list), "repositories": page(r, list)}, true
}

// asApp checks that the App signed the request.
func (f *Fake) asApp(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !f.signed(r) {
			reply(w, 401, map[string]string{"message": "A JSON web token could not be decoded"})
			return
		}
		h(w, r)
	}
}

func (f *Fake) signed(r *http.Request) bool {
	parts := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ".")
	var claims struct {
		Iss      string
		Iat, Exp int64
	}
	valid := false
	if len(parts) == 3 {
		sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		signature, _ := base64.RawURLEncoding.DecodeString(parts[2])
		b, _ := base64.RawURLEncoding.DecodeString(parts[1])
		_ = json.Unmarshal(b, &claims)
		now := time.Now().Unix()
		valid = rsa.VerifyPKCS1v15(&f.key.PublicKey, crypto.SHA256, sum[:], signature) == nil &&
			claims.Iss == clientID && claims.Iat <= now && claims.Exp > now && claims.Exp <= now+600
	}
	return valid
}

func (f *Fake) installationToken(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Repositories []int64 `json:"repository_ids"`
		Permissions  map[string]string
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if _, ok := f.installations[id]; !ok {
		reply(w, 404, map[string]string{"message": "Not Found"})
		return
	}
	for _, repo := range in.Repositories {
		if !f.has(id, repo) {
			reply(w, 422, map[string]string{"message": "There is at least one repository that does not exist or is not accessible"})
			return
		}
	}
	token := fmt.Sprintf("ghs_%d", id)
	if in.Permissions["contents"] == "write" && in.Permissions["workflows"] == "write" {
		if f.readOnly || len(in.Repositories) != 1 {
			reply(w, 422, map[string]string{"message": "The permissions requested are not granted to this installation."})
			return
		}
		token += fmt.Sprintf("_%d", in.Repositories[0])
	}
	if in.Permissions["pull_requests"] == "write" {
		if f.noPulls {
			reply(w, 422, map[string]string{"message": "The permissions requested are not granted to this installation."})
			return
		}
		token = strings.Replace(token, "ghs_", "ghs_pulls-", 1)
	}
	if (in.Permissions["actions"] == "read" || in.Permissions["contents"] == "read") && len(in.Repositories) == 1 {
		token += fmt.Sprintf("_%d", in.Repositories[0])
	}
	reply(w, 201, map[string]string{"token": token})
}

func (f *Fake) repos(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ghs_"), 10, 64)
	i, ok := f.installations[id]
	if !ok {
		reply(w, 401, map[string]string{"message": "Bad credentials"})
		return
	}
	if len(i.Repos) == 0 {
		var list []any
		for _, name := range slices.Sorted(maps.Keys(f.picked)) {
			if repo := f.picked[name]; repo.installation == id {
				list = append(list, remote(name, repo))
			}
		}
		reply(w, 200, map[string]any{"total_count": len(list), "repositories": page(r, list)})
		return
	}
	reply(w, 200, map[string]any{"total_count": len(i.Repos), "repositories": page(r, i.Repos)})
}
