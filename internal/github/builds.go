package github

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner-cargo/internal/database"
)

// Errors about builds. What they wrap says more, and holds no secret.
var (
	ErrInvalidToken = errors.New("the token of GitHub Actions is not valid")
	ErrNotLinked    = errors.New("the repository belongs to no tenant")
)

// Build is a job of GitHub Actions, as GitHub signed it.
type Build struct {
	Token        string // the ID of the token
	Repository   string // owner/name
	RepositoryID int64
	Run          string
	Ref          string // such as refs/heads/main
	// These are not checked, and can be missing.
	Attempt  int
	Workflow string // such as owner/name/.github/workflows/build.yml@refs/heads/main
	Commit   string
}

// keys are the public keys of GitHub Actions. They change now and then.
type keys struct {
	asking sync.Mutex // one asks at a time. Who has a known key does not wait for it

	mu     sync.Mutex
	list   map[string]*rsa.PublicKey
	next   time.Time // not asked for again before this
	failed error     // when they were asked for last
}

// find returns a key, or an error if it is unknown and it is too soon to ask,
// or neither.
func (k *keys) find(id string) (*rsa.PublicKey, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	switch key := k.list[id]; {
	case key != nil:
		return key, nil
	case !time.Now().Before(k.next):
		return nil, nil
	case k.failed != nil:
		return nil, k.failed
	default:
		return nil, fmt.Errorf("%w: unknown key", ErrInvalidToken)
	}
}

func (k *keys) set(list map[string]*rsa.PublicKey, err error, pause time.Duration) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if err == nil {
		k.list = list
	}
	k.failed, k.next = err, time.Now().Add(pause)
}

// actionsKey returns a key. An unknown one is asked for at most once in 30
// seconds, or 5 after a failure, because anybody can send a token that names one.
func (a *App) actionsKey(ctx context.Context, id string) (*rsa.PublicKey, error) {
	if k, err := a.keys.find(id); k != nil || err != nil {
		return k, err
	}
	a.keys.asking.Lock()
	defer a.keys.asking.Unlock()
	if k, err := a.keys.find(id); k != nil || err != nil {
		return k, err // another request asked meanwhile
	}
	var out struct {
		Keys []struct{ Kty, Kid, N, E string }
	}
	// Also if the client goes away, or it could cause this again and again.
	if err := a.call(context.WithoutCancel(ctx), http.MethodGet, a.Actions+"/.well-known/jwks", "", nil, &out); err != nil {
		a.keys.set(nil, err, 5*time.Second)
		return nil, err
	}
	list := map[string]*rsa.PublicKey{}
	for _, k := range out.Keys {
		n, err1 := base64.RawURLEncoding.DecodeString(k.N)
		e, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if k.Kty == "RSA" && err1 == nil && err2 == nil && len(n) >= 256 && len(e) > 0 && len(e) <= 4 {
			list[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
		}
	}
	a.keys.set(list, nil, 30*time.Second)
	if k := list[id]; k != nil {
		return k, nil
	}
	return nil, fmt.Errorf("%w: unknown key", ErrInvalidToken)
}

// audience is one string or a list of them.
type audience []string

func (a *audience) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*a = audience{one}
		return nil
	}
	return json.Unmarshal(b, (*[]string)(a))
}

// events may push images. Not pull_request_target and others that outsiders
// can cause.
var events = []string{"push", "workflow_dispatch"}

// MaxTokenAge is the longest that a token of a build may be valid.
const MaxTokenAge = 55 * time.Minute

var repositoryRE = regexp.MustCompile(`^[A-Za-z0-9_-]+/[A-Za-z0-9._-]+$`)

// Verify checks a token of GitHub Actions that was made for this audience.
func (a *App) Verify(ctx context.Context, token, forAudience string) (Build, error) {
	refuse := func(why string) (Build, error) { return Build{}, fmt.Errorf("%w: %s", ErrInvalidToken, why) }
	parts := strings.Split(token, ".")
	if len(parts) != 3 || len(token) > 16<<10 {
		return refuse("it is no JWT")
	}
	var header struct{ Alg, Kid string }
	var c struct {
		Iss          string
		Aud          audience
		Exp, Nbf     int64
		Jti          string
		Repository   string
		RepositoryID string `json:"repository_id"`
		RunID        string `json:"run_id"`
		EventName    string `json:"event_name"`
		Ref          string
		Attempt      string `json:"run_attempt"`
		Workflow     string `json:"workflow_ref"`
		Commit       string `json:"workflow_sha"` // the same for these events
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || json.Unmarshal(b, &header) != nil || header.Alg != "RS256" {
		return refuse("it is not signed with RS256")
	}
	key, err := a.actionsKey(ctx, header.Kid)
	if err != nil {
		return Build{}, err
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err != nil || rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], signature) != nil {
		return refuse("the signature is wrong")
	}
	if b, err = base64.RawURLEncoding.DecodeString(parts[1]); err != nil || json.Unmarshal(b, &c) != nil {
		return refuse("the claims cannot be read")
	}
	now := time.Now()
	id, err := strconv.ParseInt(c.RepositoryID, 10, 64)
	switch {
	case c.Iss != a.Actions:
		return refuse("the issuer is wrong")
	case !slices.Contains(c.Aud, forAudience):
		return refuse("the audience must be " + forAudience)
	case now.After(time.Unix(c.Exp, 0)) || now.Add(MaxTokenAge).Before(time.Unix(c.Exp, 0)):
		return refuse("it has expired")
	case now.Add(time.Minute).Before(time.Unix(c.Nbf, 0)):
		return refuse("it is not valid yet")
	case !slices.Contains(events, c.EventName):
		return refuse("the event must be " + strings.Join(events, " or "))
	case err != nil || id <= 0 || c.Jti == "" || c.RunID == "" || !repositoryRE.MatchString(c.Repository):
		return refuse("claims are missing")
	}
	attempt, _ := strconv.Atoi(c.Attempt)
	return Build{c.Jti, c.Repository, id, c.RunID, c.Ref, attempt, c.Workflow, c.Commit}, nil
}

// Owner says to which installation and tenant the repository of a build
// belongs, or ErrNotLinked.
func (a *App) Owner(ctx context.Context, db database.DB, b Build) (installation int64, tenant string, err error) {
	// Anybody on GitHub can get a valid token. GitHub answers this App only so
	// often in an hour, so strangers must not cause requests to it.
	var known bool
	if err := db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM sources WHERE repository_id = $1)", b.RepositoryID).Scan(&known); err != nil {
		return 0, "", err
	}
	if !known {
		return 0, "", ErrNotLinked
	}
	jwt, err := a.jwt()
	if err != nil {
		return 0, "", err
	}
	var i struct{ ID int64 }
	err = a.call(ctx, http.MethodGet, a.API+"/repos/"+b.Repository+"/installation", jwt, nil, &i)
	if status(err) == http.StatusNotFound {
		return 0, "", ErrNotLinked
	}
	if err != nil {
		return 0, "", err
	}
	err = db.QueryRow(ctx, "SELECT tenant FROM github_installations WHERE id = $1 AND NOT suspended", i.ID).Scan(&tenant)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", ErrNotLinked
	}
	if err != nil {
		return 0, "", err
	}
	// The name can lead to another repository by now, and this makes sure that
	// the customer picked this one: GitHub gives no token for others.
	_, err = a.installationToken(ctx, i.ID, map[string]string{"metadata": "read"}, b.RepositoryID)
	if s := status(err); s == http.StatusNotFound || s == http.StatusUnprocessableEntity {
		return 0, "", ErrNotLinked
	}
	return i.ID, tenant, err
}
