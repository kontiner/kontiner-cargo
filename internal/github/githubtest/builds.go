package githubtest

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

type repository struct{ id, installation int64 }

// Pick lets an installation use a repository, or none if it is 0.
func (f *Fake) Pick(installation, id int64, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.picked[name] = repository{id, installation}
}

func (f *Fake) repoInstallation(w http.ResponseWriter, r *http.Request) {
	repo := f.picked[r.PathValue("owner")+"/"+r.PathValue("repo")]
	if repo.installation == 0 {
		reply(w, 404, map[string]string{"message": "Not Found"})
		return
	}
	reply(w, 200, map[string]any{"id": repo.installation})
}

func (f *Fake) has(installation, id int64) bool {
	for _, r := range f.picked {
		if r.id == id && r.installation == installation {
			return true
		}
	}
	return false
}

func (f *Fake) jwks(w http.ResponseWriter, _ *http.Request) {
	f.keysAsked++
	encode := func(n *big.Int) string { return base64.RawURLEncoding.EncodeToString(n.Bytes()) }
	reply(w, 200, map[string]any{"keys": []any{map[string]string{"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "actions-1",
		"n": encode(f.key.N), "e": encode(big.NewInt(int64(f.key.E)))}}})
}

// KeysAsked says how often the keys of GitHub Actions were asked for.
func (f *Fake) KeysAsked() int { f.mu.Lock(); defer f.mu.Unlock(); return f.keysAsked }

// Token returns a token of a job, with other claims than the usual ones in
// change. A header can be changed as "header.alg" or "header.kid".
func (f *Fake) Token(t *testing.T, audience, name string, id int64, change map[string]any) string {
	t.Helper()
	now := time.Now().Unix()
	claims := map[string]any{"iss": f.App.Actions, "aud": audience, "iat": now, "nbf": now - 300, "exp": now + 300, "jti": rand.Text(),
		"sub": "repo:" + name + ":ref:refs/heads/main", "repository": name, "repository_id": strconv.FormatInt(id, 10), "run_id": "100",
		"run_attempt": "1", "event_name": "push", "ref": "refs/heads/main",
		"workflow_ref": name + "/.github/workflows/kontiner-cargo.shop.production.web.yml@refs/heads/main", "workflow_sha": strings.Repeat("c", 40)}
	header := map[string]any{"alg": "RS256", "typ": "JWT", "kid": "actions-1"}
	change = maps.Clone(change)
	for _, k := range []string{"alg", "kid"} {
		if v, ok := change["header."+k]; ok {
			header[k] = v
			delete(change, "header."+k)
		}
	}
	maps.Copy(claims, change)
	part := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(b)
	}
	text := part(header) + "." + part(claims)
	sum := sha256.Sum256([]byte(text))
	signature, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return text + "." + base64.RawURLEncoding.EncodeToString(signature)
}
