package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/savana-id/kontiner-cargo/internal/application"
	"github.com/savana-id/kontiner-cargo/internal/operation"
	"github.com/savana-id/kontiner-cargo/internal/registry/harbortest"
	"github.com/savana-id/kontiner-cargo/internal/store"
)

const privateImage = "registry.example.com/cargo-acme/shop/production/web@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func newPullAPI(t *testing.T) registryAPI {
	a := newRegistryAPI(t)
	ctx, cancel := context.WithCancel(context.Background())
	w := operation.NewWorker(a.db, a.s.log, application.Handlers(a.db, a.s.log, a.s.cluster, a.images.PreparePull))
	w.Poll = 20 * time.Millisecond
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return a
}

func (a registryAPI) box() (box string) {
	a.Helper()
	if err := a.db.QueryRow(a.Context(), "SELECT box FROM applications WHERE tenant = 'acme' AND name = 'web'").Scan(&box); err != nil {
		a.Fatal(err)
	}
	return box
}

func (a registryAPI) deploy(body string) {
	a.Helper()
	var d struct{ ID string }
	if err := json.Unmarshal([]byte(a.want(202, "owner", "POST", deploymentsPath, body)), &d); err != nil {
		a.Fatal(err)
	}
	a.eventually("deployed", func() bool {
		return strings.Contains(a.want(200, "owner", "GET", deploymentsPath+"/"+d.ID, ""), `"state":"succeeded"`)
	})
}

// secret is the robot that the Box pulls with, or "" if there is none that
// works.
func (a registryAPI) secret(box string) string {
	a.Helper()
	s := a.cluster.Secret(box, application.PullSecret)
	for _, r := range a.harbor.Robots() {
		if r.Name == string(s["username"]) && r.Secret == string(s["password"]) && string(s["registry"]) == "registry.example.com" && !r.Push && r.Project == "cargo-acme" {
			return r.Name
		}
	}
	return ""
}

func (a registryAPI) exec(sql string, args ...any) {
	a.Helper()
	if _, err := a.db.Exec(a.Context(), sql, args...); err != nil {
		a.Fatal(err)
	}
}

func (a registryAPI) rotate() {
	a.Helper()
	if err := a.images.RotatePulls(a.Context()); err != nil {
		a.Fatal(err)
	}
}

func TestApplicationsPullWithTheirOwnAccount(t *testing.T) {
	a := newPullAPI(t)
	box := a.box()
	a.deploy(`{"image":"docker.io/library/nginx@` + strings.Split(image, "@")[1] + `"}`)
	if a.cluster.Secret(box, application.PullSecret) != nil || strings.Contains(a.cluster.Manifest(box), "imagePullSecrets") {
		t.Errorf("a public image has an account to pull: %s", a.cluster.Manifest(box))
	}
	a.robots(0, "a public image")

	a.deploy(`{"image":"` + privateImage + `"}`)
	first := a.secret(box)
	if first == "" || !strings.Contains(a.cluster.Manifest(box), "imagePullSecrets:\n    - ref: "+application.PullSecret) {
		t.Fatalf("robots %+v, manifest %s", a.harbor.Robots(), a.cluster.Manifest(box))
	}
	a.deploy(`{}`) // the same image. Unused Secrets are deleted after this.
	if a.secret(box) != first {
		t.Error("the account changed, or is gone")
	}
	a.robots(1, "deployed again")
	for _, r := range a.harbor.Robots() {
		if strings.Contains(a.logs.String(), r.Secret) {
			t.Error("the log has the password")
		}
	}

	// It is replaced after a month, and the old one works for another hour.
	a.rotate()
	if a.secret(box) != first {
		t.Error("it is replaced too early")
	}
	manifest := a.cluster.Manifest(box)
	a.exec("UPDATE pull_robots SET created_at = now() - interval '31 days'")
	a.rotate()
	a.rotate()
	second := a.secret(box)
	if second == "" || second == first || a.cluster.Manifest(box) != manifest {
		t.Errorf("not replaced: %s, %s", first, second)
	}
	a.robots(2, "the hour of the old one")
	a.exec("UPDATE pull_robots SET delete_at = now() WHERE delete_at IS NOT NULL")
	a.rotate()
	a.robots(1, "after the hour")
	if a.secret(box) != second {
		t.Error("the wrong one is deleted")
	}

	// It goes with the application.
	a.want(202, "owner", "DELETE", appsPath+"/web", "")
	a.eventually("deleted", func() bool { return a.call("owner", "GET", appsPath+"/web", "").Code == 404 })
	a.rotate()
	a.robots(0, "the application is deleted")
}

func TestPullAccountsAreTriedAgain(t *testing.T) {
	a := newPullAPI(t)
	box := a.box()
	a.deploy(`{"image":"` + privateImage + `"}`)
	first := a.secret(box)
	a.exec("UPDATE pull_robots SET created_at = now() - interval '31 days'")

	a.cluster.Fail(errors.New("down"))
	if a.images.RotatePulls(t.Context()) == nil {
		t.Error("Kontiner is down: no error")
	}
	a.cluster.Fail(nil)
	if a.secret(box) != first {
		t.Error("the old account is gone")
	}
	a.robots(2, "Kontiner was down")
	a.harbor.Down(true)
	if a.images.RotatePulls(t.Context()) == nil {
		t.Error("Harbor is down: no error")
	}
	a.harbor.Down(false)
	a.rotate()
	last := a.secret(box)
	if last == "" || last == first {
		t.Error("it is not replaced")
	}
	a.exec("UPDATE pull_robots SET delete_at = now() WHERE delete_at IS NOT NULL")
	a.rotate()
	if a.robots(1, "in the end"); a.secret(box) != last {
		t.Error("the wrong one is deleted")
	}
}

// Several replicas of the program do this at once.
func TestOnePullAccountAtOnce(t *testing.T) {
	a := newPullAPI(t)
	a.exec("UPDATE applications SET private_image = true")
	errs := make(chan error)
	for i := range 6 {
		go func() {
			if i%2 == 0 {
				errs <- a.images.PreparePull(context.Background(), a.box())
			} else {
				errs <- a.images.RotatePulls(context.Background())
			}
		}()
	}
	for range 6 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	a.robots(1, "at once")

	// All of these wait for the same lock, and then only one may do it.
	a.exec("UPDATE pull_robots SET created_at = now() - interval '31 days'")
	tx, err := a.db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "SELECT FROM applications FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	box := a.box()
	for range 3 {
		go func() { errs <- a.images.PreparePull(context.Background(), box) }()
	}
	a.eventually("all wait", func() bool {
		n := 0
		err := a.db.QueryRow(t.Context(), "SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'").Scan(&n)
		return err == nil && n == 3
	})
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	a.robots(2, "one new, and the old one for an hour")
	if a.secret(a.box()) == "" {
		t.Error("it is not in the Secret")
	}
}

func TestNoPushWithoutAQuota(t *testing.T) {
	a := newRegistryAPI(t)
	for _, quota := range []int64{-1, 0} {
		a.harbor.Quota(quota)
		wantError(t, a.post("login", a.token(nil), ""), http.StatusServiceUnavailable, CodeRegistryUnavailable)
	}
	a.robots(0, "no quota")
	if !strings.Contains(a.logs.String(), "has no storage quota") {
		t.Error("the log does not say why")
	}
	a.harbor.Quota(1 << 30)
	a.login(nil)
	if !slices.ContainsFunc(a.harbor.Robots(), func(r harbortest.Robot) bool { return r.Push }) {
		t.Error("the build cannot push")
	}
}

func TestImageQuota(t *testing.T) {
	a := newRegistryAPI(t)
	const path = quotaPath + "/images"
	shown := func(want string) {
		t.Helper()
		if b := a.want(200, "viewer", "GET", quotaPath, ""); want == "" && strings.Contains(b, "images") || !strings.Contains(b, want) {
			t.Errorf("got %s, want %s", b, want)
		}
	}
	shown("") // no project yet
	for _, key := range []string{"owner", "developer", "viewer"} {
		wantError(t, a.call(key, "PUT", path, `{"limitMiB":1}`), http.StatusForbidden, CodeForbidden)
	}
	for _, body := range []string{`{}`, `{"limitMiB":0}`, `{"limitMiB":-1}`, `{"limitMiB":null}`, `{"limitMiB":1000000001}`} {
		wantError(t, a.call("platform", "PUT", path, body), http.StatusBadRequest, CodeInvalidRequest)
	}
	wantError(t, a.call("platform", "PUT", "/v1/tenants/missing/quota/images", `{"limitMiB":1}`), http.StatusNotFound, CodeNotFound)
	if p := a.harbor.Projects(); len(p) != 0 {
		t.Errorf("projects: %v", p)
	}

	// Before the first build. The one of another tenant stays.
	a.want(200, "platform", "PUT", "/v1/tenants/other/quota/images", `{"limitMiB":300}`)
	if b := a.want(200, "platform", "PUT", path, `{"limitMiB":2048}`); strings.TrimSpace(b) != `{"limitMiB":2048,"usedMiB":0,"leftMiB":2048}` {
		t.Errorf("got %s", b)
	}
	if acme, other := a.harbor.QuotaOf("cargo-acme"), a.harbor.QuotaOf("cargo-other"); acme != 2<<30 || other != 300<<20 {
		t.Errorf("got %d and %d", acme, other)
	}
	a.want(201, "platform", "POST", "/v1/tenants", `{"name":"last"}`)
	a.want(200, "platform", "PUT", "/v1/tenants/last/quota/images", `{"limitMiB":400}`)
	a.harbor.WrongQuotas = true // it finds that one
	wantError(t, a.call("platform", "PUT", path, `{"limitMiB":100}`), http.StatusServiceUnavailable, CodeRegistryUnavailable)
	a.harbor.WrongQuotas = false
	if n := a.harbor.QuotaOf("cargo-last"); n != 400<<20 {
		t.Errorf("the quota of another tenant is %d", n)
	}
	// It was deleted after the key was checked.
	if _, err := a.images.SetQuota(t.Context(), a.db, "gone", 1); !errors.Is(err, store.ErrNotFound) || slices.Contains(a.harbor.Projects(), "cargo-gone") {
		t.Errorf("a tenant that is gone: %v, %v", err, a.harbor.Projects())
	}
	a.login(nil)
	if n := a.harbor.QuotaOf("cargo-acme"); n != 2<<30 {
		t.Errorf("a build changed it to %d", n)
	}
	a.harbor.Use("cargo-acme", 1<<30+1)
	shown(`"images":{"limitMiB":2048,"usedMiB":1025,"leftMiB":1023}`)
	a.want(200, "platform", "PUT", path, `{"limitMiB":100}`)
	shown(`"images":{"limitMiB":100,"usedMiB":1025,"leftMiB":0}`)

	// What Harbor does not confirm is an error, and is not in the activity log.
	before := a.want(200, "owner", "GET", "/v1/tenants/acme/activity", "")
	if !strings.Contains(before, `"tenant.quota.images"`) {
		t.Errorf("activity: %s", before)
	}
	for what, broken := range map[string]*bool{"ignored": &a.harbor.IgnoreQuotas, "refused": &a.harbor.RefuseQuotas} {
		*broken = true
		w := a.call("platform", "PUT", path, `{"limitMiB":200}`)
		wantError(t, w, http.StatusServiceUnavailable, CodeRegistryUnavailable)
		if !strings.Contains(w.Body.String(), "did not confirm") {
			t.Errorf("%s: %s", what, w.Body)
		}
		*broken = false
	}
	a.harbor.Quota(0) // quotas are off
	wantError(t, a.call("platform", "PUT", "/v1/tenants/acme/quota/images", `{"limitMiB":200}`), http.StatusServiceUnavailable, CodeRegistryUnavailable)
	a.harbor.Quota(1 << 30)
	if after := a.want(200, "owner", "GET", "/v1/tenants/acme/activity", ""); after != before {
		t.Errorf("activity: %s", after)
	}
	a.harbor.Down(true)
	shown("") // the rest is shown
	wantError(t, a.call("platform", "PUT", path, `{"limitMiB":200}`), http.StatusServiceUnavailable, CodeRegistryUnavailable)
	a.harbor.Down(false)
	a.want(200, "platform", "PUT", path, `{"limitMiB":200}`)

	a.s.registry = nil
	shown("")
	wantError(t, a.call("platform", "PUT", path, `{"limitMiB":200}`), http.StatusNotImplemented, CodeNoRegistry)
}

// A deployment that ended keeps its operation, which goes with the tenant.
func TestDeleteATenantInUse(t *testing.T) {
	a := newPullAPI(t)
	a.deploy(`{"image":"` + privateImage + `"}`)
	wantError(t, a.call("platform", "DELETE", "/v1/tenants/acme?deleteImages=true", ""), http.StatusConflict, CodeNotEmpty)
	a.want(200, "owner", "GET", appsPath+"/web", "") // also the key still works
}
