// Package github is the GitHub App of this installation of Kontiner Cargo,
// and knows which tenant each installation of it belongs to.
package github

import (
	"bytes"
	"context"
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
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kontiner/kontiner-cargo/internal/input"
)

// ErrUnavailable means that GitHub did not answer as expected.
var ErrUnavailable = errors.New("GitHub did not answer as expected")

// Settings are those of the GitHub App. All or none are set.
type Settings struct {
	// Name is the last part of the address of the App: github.com/apps/NAME.
	Name                   string
	ClientID, ClientSecret string
	// PrivateKeyFile is the PEM file that GitHub made.
	PrivateKeyFile string
	WebhookSecret  string
}

// App talks to GitHub as the App.
type App struct {
	// API, Web, and Actions are the addresses of GitHub. The last one also signs
	// the tokens of builds. Tests change them.
	API, Web, Actions string

	s      Settings
	key    *rsa.PrivateKey
	client *http.Client
	keys   keys
}

var nameRE = regexp.MustCompile(`^[a-z0-9-]+$`)

// New reads the private key. It does not contact GitHub.
func New(s Settings) (*App, error) {
	if !nameRE.MatchString(s.Name) {
		return nil, errors.New("the name of the GitHub App must be as in github.com/apps/NAME")
	}
	b, err := os.ReadFile(s.PrivateKeyFile)
	if err != nil {
		return nil, fmt.Errorf("private key of the GitHub App: %w", err)
	}
	key, err := parseKey(b)
	if err != nil {
		return nil, fmt.Errorf("private key of the GitHub App: %w", err)
	}
	return &App{API: "https://api.github.com", Web: "https://github.com", Actions: "https://token.actions.githubusercontent.com", s: s, key: key, client: &http.Client{Timeout: 10 * time.Second}}, nil
}

func parseKey(b []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, errors.New("the file is not PEM")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	any, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if key, ok := any.(*rsa.PrivateKey); err == nil && ok {
		return key, nil
	}
	return nil, errors.New("the file has no RSA key")
}

// InstallURL is where a customer installs the App, and AuthorizeURL where one
// goes who has it installed already.
func (a *App) InstallURL(state string) string {
	return a.Web + "/apps/" + a.s.Name + "/installations/new?" + url.Values{"state": {state}}.Encode()
}

// AuthorizeURL only asks who the customer is.
func (a *App) AuthorizeURL(state string) string {
	return a.Web + "/login/oauth/authorize?" + url.Values{"client_id": {a.s.ClientID}, "state": {state}}.Encode()
}

// Signed reports whether GitHub sent this body, by the value of the header
// X-Hub-Signature-256.
func (a *App) Signed(body []byte, signature string) bool {
	hexed, ok := strings.CutPrefix(signature, "sha256=")
	got, err := hex.DecodeString(hexed)
	h := hmac.New(sha256.New, []byte(a.s.WebhookSecret))
	_, _ = h.Write(body)
	return ok && err == nil && hmac.Equal(got, h.Sum(nil))
}

// jwt proves for a few minutes that this is the App.
func (a *App) jwt() (string, error) {
	now := time.Now()
	claims, err := json.Marshal(map[string]any{"iss": a.s.ClientID, "iat": now.Add(-time.Minute).Unix(), "exp": now.Add(5 * time.Minute).Unix()})
	if err != nil {
		return "", err
	}
	text := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + base64.RawURLEncoding.EncodeToString(claims)
	sum := sha256.Sum256([]byte(text))
	signature, err := rsa.SignPKCS1v15(rand.Reader, a.key, crypto.SHA256, sum[:])
	return text + "." + base64.RawURLEncoding.EncodeToString(signature), err
}

// statusError is an answer that is not 2xx.
type statusError struct {
	status int
	text   string
}

func (e *statusError) Error() string { return e.text }
func (e *statusError) Unwrap() error { return ErrUnavailable }

// status returns the status of the answer, or 0 if err is something else.
func status(err error) int {
	var e *statusError
	if errors.As(err, &e) {
		return e.status
	}
	return 0
}

// call sends a request and reads the answer into out, if that is not nil. An error is always
// ErrUnavailable, and does not hold the token.
func (a *App) call(ctx context.Context, method, address, token string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	r, err := http.NewRequestWithContext(ctx, method, address, body)
	if err != nil {
		return err
	}
	r.Header.Set("Accept", "application/json")
	r.Header.Set("User-Agent", "kontiner-cargo")
	if in != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-GitHub-Api-Version", "2026-03-10")
	}
	res, err := a.client.Do(r)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 10<<20))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		var e struct{ Message string }
		_ = json.Unmarshal(b, &e)
		return &statusError{res.StatusCode, fmt.Sprintf("%v: %s %s: %d %.200s", ErrUnavailable, method, r.URL.Path, res.StatusCode, e.Message)}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("%w: %s %s: %w", ErrUnavailable, method, r.URL.Path, err)
	}
	return nil
}

// userToken exchanges the code that a customer brought from GitHub.
func (a *App) userToken(ctx context.Context, code string) (string, error) {
	var out struct {
		Token string `json:"access_token"`
		Error string `json:"error"`
	}
	if err := a.call(ctx, http.MethodPost, a.Web+"/login/oauth/access_token", "",
		map[string]string{"client_id": a.s.ClientID, "client_secret": a.s.ClientSecret, "code": code}, &out); err != nil {
		return "", err
	}
	if out.Error == "bad_verification_code" {
		return "", input.Error("the code is wrong, expired, or used: send the customer to GitHub again")
	}
	if out.Token == "" {
		return "", fmt.Errorf("%w: no token for a code: %.100s", ErrUnavailable, out.Error)
	}
	return out.Token, nil
}

// installationToken makes a token for these repositories of an installation,
// or for all without one. It can do no more than the permissions say, such as
// {"metadata": "read"}.
func (a *App) installationToken(ctx context.Context, id int64, permissions map[string]string, repositories ...int64) (string, error) {
	jwt, err := a.jwt()
	if err != nil {
		return "", err
	}
	in := map[string]any{"permissions": permissions}
	if len(repositories) > 0 {
		in["repository_ids"] = repositories
	}
	var out struct{ Token string }
	err = a.call(ctx, http.MethodPost, a.API+"/app/installations/"+strconv.FormatInt(id, 10)+"/access_tokens", jwt, in, &out)
	if err == nil && out.Token == "" {
		err = fmt.Errorf("%w: no token for an installation", ErrUnavailable)
	}
	return out.Token, err
}

// remote is an installation as GitHub describes it.
type remote struct {
	ID      int64
	Account struct {
		ID    int64
		Login string
		Type  string
	}
	SuspendedAt *time.Time `json:"suspended_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

const (
	pageSize = 100
	maxPages = 10
)

// errSeveral asks which of the installations of a customer is meant.
type errSeveral []remote

func (e errSeveral) Error() string {
	var names []string
	for _, r := range e {
		names = append(names, fmt.Sprintf("%d (%s)", r.ID, r.Account.Login))
	}
	return "Say which installation, with installationId: " + strings.Join(names, ", ")
}

// Several reports whether err asks which installation is meant.
func Several(err error) bool { return errors.As(err, new(errSeveral)) }

// proven returns the installation with this ID, or without one the only one
// that the customer has, after GitHub proved that the customer may decide
// about all of it. The ID is only what a browser sent: anybody can send any.
func (a *App) proven(ctx context.Context, code string, id int64) (remote, error) {
	token, err := a.userToken(ctx, code)
	if err != nil {
		return remote{}, err
	}
	var all []remote
	for page := 1; page <= maxPages; page++ {
		var out struct{ Installations []remote }
		if err := a.call(ctx, http.MethodGet, fmt.Sprintf("%s/user/installations?per_page=%d&page=%d", a.API, pageSize, page), token, nil, &out); err != nil {
			return remote{}, err
		}
		for _, r := range out.Installations {
			if (id == 0 || r.ID == id) && (r.Account.Type == "User" || r.Account.Type == "Organization") {
				all = append(all, r)
			}
		}
		if len(out.Installations) < pageSize {
			break
		}
	}
	switch {
	case len(all) == 0:
		return remote{}, input.Error("the GitHub user has no such installation of the App: install it first")
	case len(all) > 1:
		return remote{}, errSeveral(all)
	case all[0].SuspendedAt != nil:
		return remote{}, input.Error("the installation is suspended on GitHub")
	}
	return all[0], a.decides(ctx, token, all[0])
}

// decides checks that the user of the token owns the account, or administers
// every repository of the installation. GitHub also lists installations for
// members who can only read one repository: they must not get what the App may
// do in the others. Whoever installs an App can always do this.
func (a *App) decides(ctx context.Context, token string, r remote) error {
	var user struct{ ID int64 }
	if err := a.call(ctx, http.MethodGet, a.API+"/user", token, nil, &user); err != nil {
		return err
	}
	if r.Account.Type == "User" && user.ID != 0 && r.Account.ID == user.ID {
		return nil
	}
	refused := input.Error("the GitHub user must be an administrator of every repository of the installation")

	own, err := a.installationToken(ctx, r.ID, map[string]string{"metadata": "read"})
	if err != nil {
		return err
	}
	var has struct {
		Total int `json:"total_count"`
	}
	if err := a.call(ctx, http.MethodGet, a.API+"/installation/repositories?per_page=1", own, nil, &has); err != nil {
		return err
	}
	if has.Total > pageSize*maxPages {
		return input.Error(fmt.Sprintf("the installation has more than %d repositories: select only those to deploy, on GitHub", pageSize*maxPages))
	}
	if has.Total == 0 {
		return refused // nothing proves it
	}
	seen := map[int64]bool{}
	for page := 1; page <= maxPages; page++ {
		var out struct {
			Repositories []struct {
				ID          int64
				Permissions struct{ Admin bool }
			}
		}
		if err := a.call(ctx, http.MethodGet, fmt.Sprintf("%s/user/installations/%d/repositories?per_page=%d&page=%d", a.API, r.ID, pageSize, page), token, nil, &out); err != nil {
			return err
		}
		for _, repo := range out.Repositories {
			if !repo.Permissions.Admin {
				return refused
			}
			seen[repo.ID] = true
		}
		if len(out.Repositories) < pageSize {
			break
		}
	}
	if len(seen) < has.Total {
		return refused // there are some that the user cannot even see
	}
	return nil
}
