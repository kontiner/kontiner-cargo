package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner-cargo/internal/database"
	"github.com/savana-id/kontiner-cargo/internal/input"
	"github.com/savana-id/kontiner-cargo/internal/store"
)

// Run is a run of a workflow, as GitHub describes it.
type Run struct {
	ID         int64
	Attempt    int       `json:"run_attempt"`
	Commit     string    `json:"head_sha"`
	Branch     string    `json:"head_branch"`
	Title      string    `json:"display_title"`
	URL        string    `json:"html_url"`
	Path       string    // of the workflow
	Status     string    // completed, or what it waits for
	Conclusion string    // once it is completed
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// RunEvent is the webhook workflow_run.
type RunEvent struct {
	Run        Run `json:"workflow_run"`
	Repository struct {
		ID       int64
		FullName string `json:"full_name"`
	}
	Installation struct{ ID int64 }
}

// GetRun asks for a run. It returns ErrNotLinked if GitHub does not say, such
// as because it is deleted, or the App may not read it any more.
func (a *App) GetRun(ctx context.Context, db database.DB, tenant string, installation, repositoryID int64, repository string, run int64) (Run, error) {
	var refused input.Error
	if err := linked(ctx, db, tenant, installation); errors.Is(err, store.ErrNotFound) || errors.As(err, &refused) {
		return Run{}, ErrNotLinked
	} else if err != nil {
		return Run{}, err
	}
	unknown := func(err error) bool {
		return slices.Contains([]int{http.StatusForbidden, http.StatusNotFound, http.StatusUnprocessableEntity}, status(err))
	}
	token, err := a.installationToken(ctx, installation, map[string]string{"actions": "read"}, repositoryID)
	if unknown(err) {
		return Run{}, ErrNotLinked
	}
	if err != nil {
		return Run{}, err
	}
	var r Run
	err = a.call(ctx, http.MethodGet, fmt.Sprintf("%s/repos/%s/actions/runs/%d", a.API, repository, run), token, nil, &r)
	if unknown(err) {
		err = ErrNotLinked
	}
	return r, err
}

// Head returns the newest commit of the branch that a build is of.
func (a *App) Head(ctx context.Context, installation int64, b Build) (string, error) {
	token, err := a.installationToken(ctx, installation, map[string]string{"contents": "read"}, b.RepositoryID)
	if err != nil {
		return "", err
	}
	var out struct{ Object struct{ Sha string } }
	err = a.call(ctx, http.MethodGet, a.API+"/repos/"+b.Repository+"/git/ref/"+strings.TrimPrefix(b.Ref, "refs/"), token, nil, &out)
	if status(err) == http.StatusNotFound {
		return "", nil // the branch is gone
	}
	return out.Object.Sha, err
}

// BuiltBy returns the application that the workflow of a build is for, or
// ErrNotLinked.
func BuiltBy(ctx context.Context, db database.DB, tenant string, b Build) (Target, error) {
	path, _, _ := strings.Cut(strings.TrimPrefix(b.Workflow, b.Repository+"/"), "@")
	t := Target{Tenant: tenant}
	err := db.QueryRow(ctx, `SELECT a.box, a.project, a.environment, a.name FROM sources s JOIN applications a USING (box)
		WHERE s.tenant = $1 AND s.repository_id = $2 AND 'refs/heads/' || s.branch = $3 AND s.workflow = $4`,
		tenant, b.RepositoryID, b.Ref, path).Scan(&t.Box, &t.Project, &t.Environment, &t.Application)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotLinked
	}
	return t, err
}
