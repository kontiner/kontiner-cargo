// Package registry gives builds a short permission to push to Harbor, and
// keeps the images of tenants apart. Each tenant has a project there.
package registry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/savana-id/kontiner-cargo/internal/github"
	"github.com/savana-id/kontiner-cargo/internal/input"
	"github.com/savana-id/kontiner-cargo/internal/kontiner"
)

// ErrUnavailable means that Harbor did not answer as expected.
var ErrUnavailable = errors.New("Harbor did not answer as expected")

// Settings are those of Harbor. All or none are set.
type Settings struct {
	// Audience is the address of this program on the internet. Builds ask
	// GitHub for a token that is only for it.
	Audience string
	// URL is the address of Harbor, such as https://registry.example.com.
	URL string
	// User may make projects, and robots in them.
	User, Password string
}

// CheckURL says what is wrong with an address, without the address itself.
func CheckURL(address string) error {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return errors.New("must be like https://example.com, without a path or a / at the end")
	}
	return nil
}

// Registry is a Harbor.
type Registry struct {
	// API is the address of Harbor. Tests change it.
	API string

	s    Settings
	host string
	db   *pgxpool.Pool
	log  *slog.Logger
	app  *github.App
	// cluster gets the accounts to pull. It is nil if there is none.
	cluster kontiner.Cluster
	client  *http.Client
}

// New returns the registry. It does not contact Harbor.
func New(db *pgxpool.Pool, log *slog.Logger, app *github.App, cluster kontiner.Cluster, s Settings) (*Registry, error) {
	if err := errors.Join(CheckURL(s.URL), CheckURL(s.Audience)); err != nil {
		return nil, err
	}
	u, err := url.Parse(s.URL)
	if err != nil {
		return nil, err
	}
	return &Registry{API: s.URL, s: s, host: strings.ToLower(u.Host), db: db, log: log, app: app, cluster: cluster, client: &http.Client{Timeout: 10 * time.Second}}, nil
}

// Audience is the address that builds get their permission from.
func (r *Registry) Audience() string { return r.s.Audience }

// Image is the full name of an image that the workflow of an application pushed.
func (r *Registry) Image(t github.Target, tag, digest string) string {
	name := r.host + "/" + Project(t.Tenant) + "/" + t.Project + "/" + t.Environment + "/" + t.Application
	if tag != "" {
		name += ":" + tag
	}
	return name + "@" + digest
}

// Project is the name of the project of a tenant. Harbor allows no "--",
// which the name of a tenant can have.
func Project(tenant string) string {
	if strings.Contains(tenant, "--") {
		sum := sha256.Sum256([]byte(tenant))
		return "cargo." + hex.EncodeToString(sum[:16]) // no other name has the "."
	}
	return "cargo-" + tenant
}

func hostname(host string) string {
	name, _, _ := strings.Cut(strings.ToLower(host), ":")
	return strings.TrimRight(name, ".")
}

// Nothing that a server could read as another path, such as "..".
var repositoryRE = regexp.MustCompile(`^[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*)*$`)

// MayUse refuses an image of this registry that is not of the tenant. Without
// a registry, every image may be used, and so may those of other registries.
func (r *Registry) MayUse(tenant, image string) error {
	if r == nil {
		return nil
	}
	host, rest, _ := strings.Cut(image, "/")
	if hostname(host) != hostname(r.host) {
		return nil
	}
	name, _, _ := strings.Cut(rest, "@")
	name, _, _ = strings.Cut(name, ":")
	if host != r.host || !repositoryRE.MatchString(name) || !strings.HasPrefix(name, Project(tenant)+"/") {
		return input.Error("image must be one of this tenant: from this registry only those in " + r.host + "/" + Project(tenant) + "/ can be used")
	}
	return nil
}

// call sends a request to Harbor and returns the status. It is an error if
// that is not 2xx or one of the others that are expected.
func (r *Registry) call(ctx context.Context, method, path string, in, out any, expected ...int) (int, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, r.API+"/api/v2.0"+path, body)
	if err != nil {
		return 0, err
	}
	req.SetBasicAuth(r.s.User, r.s.Password)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "kontiner-cargo")
	res, err := r.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	for _, status := range expected {
		if res.StatusCode == status {
			return status, nil
		}
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		var e struct{ Errors []struct{ Message string } }
		_ = json.Unmarshal(b, &e)
		return 0, fmt.Errorf("%w: %s %s: %d %.300v", ErrUnavailable, method, path, res.StatusCode, e.Errors)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return 0, fmt.Errorf("%w: %s %s: %w", ErrUnavailable, method, path, err)
		}
	}
	return res.StatusCode, nil
}

// makeProject makes the project of a tenant, if there is none. Nobody can read
// it without signing in. It gets the quota that Harbor gives new projects.
func (r *Registry) makeProject(ctx context.Context, tenant string) error {
	name := Project(tenant)
	if _, err := r.db.Exec(ctx, "INSERT INTO harbor_projects (name, tenant) VALUES ($1, $2) ON CONFLICT DO NOTHING", name, tenant); err != nil {
		return err
	}
	status, err := r.call(ctx, http.MethodPost, "/projects", map[string]any{"project_name": name, "metadata": map[string]string{"public": "false"}}, nil, http.StatusConflict)
	if err != nil || status == http.StatusConflict {
		return err
	}
	_, err = r.db.Exec(context.WithoutCancel(ctx), "UPDATE harbor_projects SET made = true WHERE name = $1", name)
	return err
}

// checkQuota refuses a project that can fill the disk of the registry.
func (r *Registry) checkQuota(ctx context.Context, name string) error {
	var out struct {
		Quota struct{ Hard struct{ Storage int64 } }
	}
	if _, err := r.call(ctx, http.MethodGet, "/projects/"+name+"/summary", nil, &out); err != nil {
		return err
	}
	if out.Quota.Hard.Storage <= 0 { // -1 is no limit, and it is missing if quotas are off
		return fmt.Errorf("%w: the project %s has no storage quota, or the user of KONTINER_CARGO_HARBOR_USER may not read it", ErrUnavailable, name)
	}
	return nil
}

type robot struct {
	ID           int64
	Name, Secret string
}

// makeRobot makes an account for the repositories of one project, which can do
// only the actions. Harbor ends it after some days, should nobody delete it.
func (r *Registry) makeRobot(ctx context.Context, project, name, description string, days int, actions ...string) (robot, error) {
	var out robot
	access := []any{}
	for _, action := range actions {
		access = append(access, map[string]string{"resource": "repository", "action": action})
	}
	_, err := r.call(ctx, http.MethodPost, "/robots", map[string]any{
		"name": name, "description": description, "level": "project", "duration": days,
		"permissions": []any{map[string]any{"kind": "project", "namespace": project, "access": access}},
	}, &out)
	if err == nil && (out.ID == 0 || out.Name == "" || out.Secret == "") {
		err = fmt.Errorf("%w: a robot without a name or secret", ErrUnavailable)
	}
	return out, err
}

// deleteRobot is no error if it is gone.
func (r *Registry) deleteRobot(ctx context.Context, id int64) error {
	_, err := r.call(ctx, http.MethodDelete, "/robots/"+strconv.FormatInt(id, 10), nil, nil, http.StatusNotFound)
	return err
}
