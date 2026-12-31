package registry

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner-cargo/internal/application"
)

const (
	// cleanEvery is how often the old images of a tenant are deleted.
	cleanEvery = time.Hour
	// fresh is how long every image stays, so that one that was just pushed is
	// not deleted before its build says so.
	fresh = 24 * time.Hour
	// pageSize is the most that Harbor gives.
	pageSize = 100
	// maxPages keeps a mistake from running forever.
	maxPages = 100
)

// kept has the digests of the images of a tenant that stay: for each
// application the ones it can go back to and the one in use, those of the last
// deployment and of the ones that wait, and those of its last builds, which can
// be waiting for somebody to deploy them. An application can use the image of
// another one, so this is not only about one repository.
const kept = `WITH d AS (
		SELECT d.box, d.seq, split_part(d.image, '@', 2) AS digest, o.state
		FROM deployments d JOIN operations o ON o.id = d.operation JOIN applications a ON a.box = d.box WHERE a.tenant = $1)
	SELECT digest FROM (
		SELECT digest, row_number() OVER (PARTITION BY box ORDER BY max(seq) DESC) AS n FROM d WHERE state = 'succeeded' GROUP BY box, digest) worked
	WHERE n <= $2 + 1
	UNION SELECT digest FROM d WHERE state IN ('queued', 'running') OR seq IN (SELECT max(seq) FROM d GROUP BY box)
	UNION SELECT split_part(image, '@', 2) FROM (
		SELECT b.image, row_number() OVER (PARTITION BY b.box ORDER BY b.seq DESC) AS n
		FROM builds b JOIN applications a ON a.box = b.box WHERE a.tenant = $1 AND b.image <> '') built
	WHERE n <= $2`

// CleanImages deletes the projects of tenants that are gone, and the old images
// of some of the others. Harbor frees the disk when it collects garbage.
func (r *Registry) CleanImages(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	return errors.Join(r.deleteProjects(ctx), r.deleteImages(ctx))
}

func (r *Registry) deleteProjects(ctx context.Context) error {
	rows, err := r.db.Query(ctx, "SELECT name FROM harbor_projects p WHERE made AND NOT EXISTS (SELECT FROM tenants WHERE name = p.tenant) ORDER BY name LIMIT 20")
	if err != nil {
		return err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	var errs []error
	for _, name := range names {
		errs = append(errs, r.deleteProject(ctx, name))
	}
	return errors.Join(errs...)
}

func (r *Registry) deleteProject(ctx context.Context, name string) error {
	// Harbor deletes only an empty one.
	repositories, err := r.repositories(ctx, name)
	if err != nil {
		return err
	}
	for _, repository := range repositories {
		if _, err := r.call(ctx, http.MethodDelete, repositoryPath(name, repository), nil, nil, http.StatusNotFound); err != nil {
			return err
		}
	}
	if _, err := r.call(ctx, http.MethodDelete, "/projects/"+name, nil, nil, http.StatusNotFound); err != nil {
		return err
	}
	r.log.Info("project of a deleted tenant deleted", "project", name, "repositories", len(repositories))
	_, err = r.db.Exec(ctx, "DELETE FROM harbor_projects WHERE name = $1", name)
	return err
}

func (r *Registry) deleteImages(ctx context.Context) error {
	// It counts as done at once, so that other replicas do other ones.
	rows, err := r.db.Query(ctx, `UPDATE harbor_projects SET cleaned_at = now() WHERE name IN (
			SELECT name FROM harbor_projects WHERE made AND cleaned_at < now() - $1::interval ORDER BY cleaned_at LIMIT 5 FOR UPDATE SKIP LOCKED)
		RETURNING name, tenant`, cleanEvery)
	if err != nil {
		return err
	}
	type project struct{ Name, Tenant string }
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[project])
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range list {
		if err := r.cleanProject(ctx, p.Name, p.Tenant); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p.Name, err))
		}
	}
	return errors.Join(errs...)
}

func (r *Registry) cleanProject(ctx context.Context, project, tenant string) error {
	repositories, err := r.repositories(ctx, project)
	if err != nil {
		return err
	}
	deleted := 0
	for _, repository := range repositories {
		type artifact struct {
			Digest   string
			PushTime time.Time `json:"push_time"`
		}
		artifacts, err := list[artifact](ctx, r, repositoryPath(project, repository)+"/artifacts?with_tag=false&")
		if err != nil {
			return err
		}
		// After the list, and for each repository: what is deployed meanwhile stays.
		rows, err := r.db.Query(ctx, kept, tenant, application.KeptImages)
		if err != nil {
			return err
		}
		digests, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		stays := map[string]bool{}
		for _, d := range digests {
			stays[d] = true
		}
		for _, a := range artifacts {
			if stays[a.Digest] || a.Digest == "" || time.Since(a.PushTime) < fresh {
				continue
			}
			// 412: it is a part of another one, and goes with that.
			status, err := r.call(ctx, http.MethodDelete, repositoryPath(project, repository)+"/artifacts/"+a.Digest, nil, nil, http.StatusNotFound, http.StatusPreconditionFailed)
			if err != nil {
				return err
			}
			if status == http.StatusOK {
				deleted++
			}
		}
	}
	if deleted > 0 {
		r.log.Info("old images deleted", "tenant", tenant, "images", deleted)
	}
	return nil
}

// repositories returns the names of the repositories of a project, without the
// name of the project.
func (r *Registry) repositories(ctx context.Context, project string) ([]string, error) {
	type repository struct{ Name string }
	all, err := list[repository](ctx, r, "/projects/"+project+"/repositories?")
	var names []string
	for _, r := range all {
		if name, ok := strings.CutPrefix(r.Name, project+"/"); ok && name != "" {
			names = append(names, name)
		}
	}
	return names, err
}

// repositoryPath encodes the name twice, as Harbor wants it.
func repositoryPath(project, repository string) string {
	return "/projects/" + project + "/repositories/" + url.PathEscape(url.PathEscape(repository))
}

// list gets all pages. A missing project or repository has none.
func list[T any](ctx context.Context, r *Registry, path string) ([]T, error) {
	var all []T
	for page := 1; page <= maxPages; page++ {
		var some []T
		if _, err := r.call(ctx, http.MethodGet, fmt.Sprintf("%spage=%d&page_size=%d", path, page, pageSize), nil, &some, http.StatusNotFound); err != nil {
			return nil, err
		}
		all = append(all, some...)
		if len(some) < pageSize {
			break
		}
	}
	return all, nil
}
