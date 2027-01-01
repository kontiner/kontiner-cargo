package server

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const webRepository = "cargo-acme/shop/production/web"

func digestOf(n int) string { return fmt.Sprintf("sha256:%064x", n) }

// old puts images that are not new any more into a repository.
func (a registryAPI) old(repository string, numbers ...int) {
	for _, n := range numbers {
		a.harbor.Push(repository, digestOf(n), time.Now().Add(-25*time.Hour), false)
	}
}

func (a registryAPI) cleanImages() {
	a.Helper()
	a.exec("UPDATE harbor_projects SET cleaned_at = now() - interval '61 minutes'")
	if err := a.images.CleanImages(a.Context()); err != nil {
		a.Fatal(err)
	}
}

func (a registryAPI) has(repository string, numbers ...int) {
	a.Helper()
	var want []string
	for _, n := range numbers {
		want = append(want, digestOf(n))
	}
	if got := a.harbor.Images(repository); !slices.Equal(got, want) {
		a.Errorf("%s has\n%s\nwant\n%s", repository, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// deployed makes a deployment that ended, or that waits.
func (a registryAPI) deployed(application string, n int, state string) {
	a.Helper()
	a.want(202, "owner", "POST", appsPath+"/"+application+"/deployments", `{"image":"registry.example.com/`+webRepository+"@"+digestOf(n)+`"}`)
	a.exec(`UPDATE operations SET state = $1, finished_at = CASE WHEN $1 IN ('succeeded', 'failed') THEN now() END, reason = ''
		WHERE seq = (SELECT max(seq) FROM operations)`, state)
}

func TestOldImagesAreDeleted(t *testing.T) {
	a := newRegistryAPI(t)
	a.login(nil) // makes the project
	for n := range 20 {
		a.old(webRepository, n+1)
	}
	for n := 1; n <= 8; n++ {
		a.deployed("web", n, "succeeded")
	}
	a.deployed("web", 3, "succeeded") // again, so it is one of the last
	a.deployed("web", 9, "failed")
	a.deployed("web", 10, "queued")
	a.deployed("web", 11, "failed") // the last one
	// Another application uses an image of this one.
	a.want(201, "owner", "POST", appsPath, `{"name":"api"}`)
	a.deployed("api", 1, "succeeded")
	// Builds that nobody deployed yet.
	for n := 12; n <= 18; n++ {
		a.exec(`INSERT INTO builds (box, run, attempt, installation, repository_id, repository, commit, title, url, state, image)
			VALUES ($1, $2, 1, 7, 70, '', '', '', '', 'running', 'x@' || $3)`, a.box(), n, digestOf(n))
	}
	a.harbor.Push(webRepository, digestOf(21), time.Now().Add(-23*time.Hour), false) // new
	a.harbor.Push(webRepository, digestOf(22), time.Now().Add(-25*time.Hour), true)  // part of another
	a.old("cargo-acme/other", 1, 2)
	a.old("cargo-other/web", 2) // of another tenant, and not ours

	if err := a.images.CleanImages(t.Context()); err != nil { // too early
		t.Fatal(err)
	}
	if n := len(a.harbor.Images(webRepository)); n != 22 {
		t.Errorf("%d images", n)
	}
	a.cleanImages()
	// 3 to 8 worked last. 9 failed, and is not the last one.
	a.has(webRepository, 1, 3, 4, 5, 6, 7, 8, 10, 11, 14, 15, 16, 17, 18, 21, 22)
	a.has("cargo-acme/other", 1)
	a.has("cargo-other/web", 2)

	// Whatever the API offers for a rollback is there.
	targets := a.want(200, "owner", "GET", appsPath+"/web/rollbacks", "")
	for n := 3; n <= 8; n++ {
		if !strings.Contains(targets, digestOf(n)) {
			t.Errorf("%d is no target: %s", n, targets)
		}
	}
	a.harbor.Down(true)
	a.exec("UPDATE harbor_projects SET cleaned_at = now() - interval '61 minutes'")
	if a.images.CleanImages(t.Context()) == nil {
		t.Error("no error")
	}
}

func TestManyImages(t *testing.T) {
	a := newRegistryAPI(t)
	a.login(nil)
	for n := range 230 {
		a.old(webRepository, n+1)
	}
	for n := range 110 {
		a.old(fmt.Sprintf("cargo-acme/r%d", n), 1)
	}
	a.deployed("web", 229, "succeeded")
	a.cleanImages()
	a.has(webRepository, 229)
	a.has("cargo-acme/r109")
}

func TestProjectOfADeletedTenant(t *testing.T) {
	a := newRegistryAPI(t)
	a.login(nil)
	a.old(webRepository, 1)
	a.old("cargo-acme/other", 1)
	a.old("cargo-other/web", 1)
	a.want(202, "owner", "DELETE", appsPath+"/web", "")
	a.exec("DELETE FROM applications") // as the worker does
	a.exec("DELETE FROM operations")
	a.want(204, "platform", "DELETE", environmentsPath+"/production", "")
	a.want(204, "platform", "DELETE", projectsPath+"/shop", "")
	images := func(want, b string) {
		t.Helper()
		if !strings.Contains(b, `"images":"`+want+`"`) {
			t.Errorf("got %s, want %s", b, want)
		}
	}
	images("deleting", a.want(202, "platform", "DELETE", "/v1/tenants/acme?deleteImages=true", ""))

	a.harbor.Down(true)
	if a.images.CleanImages(t.Context()) == nil {
		t.Error("no error")
	}
	images("deleting", a.want(200, "platform", "GET", "/v1/deleted-tenants/acme", "")) // until Harbor has done it
	a.harbor.Down(false)
	a.cleanImages()
	images("deleted", a.want(200, "platform", "GET", "/v1/deleted-tenants/acme", ""))
	if p := a.harbor.Projects(); slices.Contains(p, "cargo-acme") || !slices.Contains(p, "cargo-other") {
		t.Errorf("projects %v", p)
	}
	a.robots(0, "the tenant is deleted")
}

// A project that was there before is not ours to delete.
func TestProjectOfTheOperator(t *testing.T) {
	a := newRegistryAPI(t)
	a.old(webRepository, 1, 2)
	a.login(nil)
	a.cleanImages()
	a.has(webRepository, 1, 2)
	a.exec("INSERT INTO tenant_names (name, deleted_at) VALUES ('gone', now())")
	a.exec("UPDATE harbor_projects SET tenant = 'gone'")
	if b := a.want(200, "platform", "GET", "/v1/deleted-tenants/gone", ""); !strings.Contains(b, `"images":"kept"`) {
		t.Errorf("got %s", b)
	}
	a.cleanImages()
	a.has(webRepository, 1, 2)
}
