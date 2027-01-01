package github

import (
	"context"
	_ "embed" // for the workflow
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kontiner/kontiner-cargo/internal/database"
	"github.com/kontiner/kontiner-cargo/internal/input"
	"github.com/kontiner/kontiner-cargo/internal/store"
)

// Repository is one that the customer let the App use.
type Repository struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"` // owner/name
	Private       bool   `json:"private"`
	DefaultBranch string `json:"defaultBranch"`
}

type remoteRepository struct {
	ID            int64
	FullName      string `json:"full_name"`
	Private       bool
	DefaultBranch string `json:"default_branch"`
	Archived      bool
}

// linked makes sure that the tenant may use an installation.
func linked(ctx context.Context, db database.DB, tenant string, id int64) error {
	var suspended bool
	err := db.QueryRow(ctx, "SELECT suspended FROM github_installations WHERE tenant = $1 AND id = $2", tenant, id).Scan(&suspended)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.ErrNotFound
	}
	if err == nil && suspended {
		err = input.Error("the installation is suspended on GitHub")
	}
	return err
}

// Repositories returns a page of the repositories of an installation, and
// whether there are more.
func (a *App) Repositories(ctx context.Context, db database.DB, tenant string, installation int64, page, size int) ([]Repository, bool, error) {
	if err := linked(ctx, db, tenant, installation); err != nil {
		return nil, false, err
	}
	token, err := a.installationToken(ctx, installation, map[string]string{"metadata": "read"})
	if err != nil {
		return nil, false, err
	}
	var out struct {
		Total        int `json:"total_count"`
		Repositories []remoteRepository
	}
	if err := a.call(ctx, http.MethodGet, fmt.Sprintf("%s/installation/repositories?per_page=%d&page=%d", a.API, size, page), token, nil, &out); err != nil {
		return nil, false, err
	}
	list := []Repository{}
	for _, r := range out.Repositories {
		list = append(list, Repository{r.ID, r.FullName, r.Private, r.DefaultBranch})
	}
	return list, page*size < out.Total, nil
}

// Source says what an application is built from.
type Source struct {
	InstallationID int64  `json:"installationId"`
	Repository     string `json:"repository"`
	Branch         string `json:"branch"`
	// Directory has the Dockerfile, or what Railpack is to build.
	Directory   string    `json:"directory"`
	Workflow    string    `json:"workflow"`
	ConnectedAt time.Time `json:"connectedAt"`
}

const sourceColumns = "installation, repository, branch, directory, workflow, connected_at"

// Target is the application that is built. Its names are checked.
type Target struct{ Box, Tenant, Project, Environment, Application string }

// GetSource returns what an application is built from.
func GetSource(ctx context.Context, db database.DB, box string) (Source, error) {
	return store.One[Source](ctx, db, "SELECT "+sourceColumns+" FROM sources WHERE box = $1", box)
}

// Nothing that means something else in a pattern, a path, YAML, or a shell.
var pathRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*(/[A-Za-z0-9_][A-Za-z0-9._-]*)*$`)

func validPath(s string) bool {
	return len(s) <= 200 && pathRE.MatchString(s) && !strings.Contains(s, "..")
}

//go:embed workflow.yml
var workflowTemplate string

// actionCommit is the commit of this program, which a release sets when it is
// built (install/Containerfile). Builds use action.yml from there, so that the
// two always fit, and nobody can change what runs in a customer's build later.
var actionCommit string

// Action returns the action that builds use, and whether it is pinned to a
// commit. A program that does not know its commit uses what is on main.
func Action() (uses string, pinned bool) {
	if actionCommit == "" {
		return "kontiner/kontiner-cargo@main", false
	}
	return "kontiner/kontiner-cargo@" + actionCommit, true
}

// marker is the first line of every workflow that is made here.
var marker, _, _ = strings.Cut(workflowTemplate, "\n")

func (t Target) path() string {
	return ".github/workflows/kontiner-cargo." + t.Project + "." + t.Environment + "." + t.Application + ".yml"
}

// Workflow returns the workflow that builds an application, and pushes it with
// the permission that the program at cargo gives.
func Workflow(t Target, cargo, branch, directory string) string {
	action, _ := Action()
	return strings.NewReplacer("@@ACTION@@", action, "@@NAME@@", t.Project+"/"+t.Environment+"/"+t.Application, "@@BRANCH@@", branch,
		"@@DIRECTORY@@", directory, "@@CARGO@@", cargo).Replace(workflowTemplate)
}

// Connect writes the workflow to a repository, which starts the first build.
// Without a branch it is the default one. The application is locked, so that
// this is not done twice at once.
func (a *App) Connect(ctx context.Context, tx pgx.Tx, t Target, cargo string, installation int64, repository, branch, directory string) (Source, error) {
	if directory == "" {
		directory = "."
	}
	switch {
	case !repositoryRE.MatchString(repository) || strings.HasSuffix(repository, "/.") || strings.HasSuffix(repository, "/.."):
		return Source{}, input.Error("repository must be like owner/name")
	case branch != "" && !validPath(branch):
		return Source{}, input.Error("branch can have only letters, digits, and . _ - /")
	case directory != "." && !validPath(directory):
		return Source{}, input.Error("directory must be a path in the repository such as apps/web, with only letters, digits, and . _ - /")
	}
	if err := linked(ctx, tx, t.Tenant, installation); errors.Is(err, store.ErrNotFound) {
		return Source{}, input.Error("installationId must be a linked installation of this tenant")
	} else if err != nil {
		return Source{}, err
	}
	reader, err := a.installationToken(ctx, installation, map[string]string{"metadata": "read"})
	if err != nil {
		return Source{}, err
	}
	var r remoteRepository
	err = a.call(ctx, http.MethodGet, a.API+"/repos/"+repository, reader, nil, &r)
	if status(err) == http.StatusNotFound {
		return Source{}, input.Error("the installation has no such repository: pick it on GitHub")
	}
	if err != nil {
		return Source{}, err
	}
	if r.Archived {
		return Source{}, input.Error("the repository is archived")
	}
	if branch == "" {
		if branch = r.DefaultBranch; !validPath(branch) {
			return Source{}, input.Error("the name of the default branch cannot be used: it can have only letters, digits, and . _ - /")
		}
	}
	token, err := a.writer(ctx, installation, r.ID)
	if err != nil {
		return Source{}, err
	}

	before, err := store.One[struct {
		Source
		RepositoryID int64
	}](ctx, tx, "SELECT "+sourceColumns+", repository_id FROM sources WHERE box = $1", t.Box)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return Source{}, err
	}
	moved := err == nil && (before.RepositoryID != r.ID || before.Branch != branch)
	if err := a.write(ctx, token, r.FullName, branch, t.path(), Workflow(t, cargo, branch, directory), "Deploy with Kontiner Cargo"); err != nil {
		return Source{}, err
	}
	after, err := store.One[Source](ctx, tx, `INSERT INTO sources (box, tenant, installation, repository_id, repository, branch, directory, workflow)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (box) DO UPDATE SET installation = $3, repository_id = $4, repository = $5, branch = $6, directory = $7, workflow = $8, connected_at = now()
		RETURNING `+sourceColumns, t.Box, t.Tenant, installation, r.ID, r.FullName, branch, directory, t.path())
	if err != nil || !moved {
		return after, err
	}
	if err := endPushes(ctx, tx, t.Tenant, before.RepositoryID, before.Branch); err != nil {
		return Source{}, err
	}
	a.forget(ctx, tx, t.Tenant, before.Source, before.RepositoryID)
	return after, nil
}

// Disconnect stops the builds of an application, and deletes the workflow. If
// GitHub does not let it, the file stays, but its builds may not push. So
// removed says whether the file is gone.
func (a *App) Disconnect(ctx context.Context, tx pgx.Tx, tenant, box string) (removed bool, err error) {
	s, err := store.One[struct {
		Source
		RepositoryID int64
	}](ctx, tx, "DELETE FROM sources WHERE box = $1 RETURNING "+sourceColumns+", repository_id", box)
	if err != nil {
		return false, err
	}
	if err := endPushes(ctx, tx, tenant, s.RepositoryID, s.Branch); err != nil {
		return false, err
	}
	return a.forget(ctx, tx, tenant, s.Source, s.RepositoryID), nil
}

// endPushes ends what builds of a branch may push now, unless another
// application is built from it too.
func endPushes(ctx context.Context, tx pgx.Tx, tenant string, repository int64, branch string) error {
	_, err := tx.Exec(ctx, `UPDATE registry_logins SET expires_at = now()
		WHERE tenant = $1 AND repository = $2 AND ref = 'refs/heads/' || $3 AND expires_at > now()
			AND NOT EXISTS (SELECT FROM sources WHERE tenant = $1 AND repository_id = $2 AND branch = $3)`, tenant, repository, branch)
	return err
}

// forget deletes a workflow if it can.
func (a *App) forget(ctx context.Context, db database.DB, tenant string, s Source, repository int64) bool {
	if a == nil || linked(ctx, db, tenant, s.InstallationID) != nil {
		return false
	}
	token, err := a.writer(ctx, s.InstallationID, repository)
	return err == nil && a.write(ctx, token, s.Repository, s.Branch, s.Workflow, "", "Stop deploying with Kontiner Cargo") == nil
}

// writer makes a token that can change files of one repository. This also
// makes sure that the customer picked it: anybody can read a public one.
func (a *App) writer(ctx context.Context, installation, repository int64) (string, error) {
	token, err := a.installationToken(ctx, installation, map[string]string{"contents": "write", "workflows": "write"}, repository)
	if s := status(err); s == http.StatusNotFound || s == http.StatusUnprocessableEntity || s == http.StatusForbidden {
		return "", input.Error("the App may not write to this repository: pick it on GitHub, and accept all permissions that the App asks for")
	}
	return token, err
}

// write makes a file the same as content, or deletes it if that is empty. It
// leaves a file alone that was not made here.
func (a *App) write(ctx context.Context, token, repository, branch, path, content, message string) error {
	address := a.API + "/repos/" + repository + "/contents/" + path
	var now struct{ Sha, Content string }
	err := a.call(ctx, http.MethodGet, address+"?"+url.Values{"ref": {branch}}.Encode(), token, nil, &now)
	missing := status(err) == http.StatusNotFound
	if err != nil && !missing {
		return err
	}
	if missing && content == "" {
		return nil
	}
	in := map[string]string{"message": message, "branch": branch}
	if !missing {
		old, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(now.Content, "\n", ""))
		if err != nil || !strings.HasPrefix(string(old), marker) {
			return input.Error("the repository has a file " + path + " that Kontiner Cargo did not make: delete or rename it")
		}
		if string(old) == content {
			return nil
		}
		in["sha"] = now.Sha
	}
	method := http.MethodDelete
	if content != "" {
		method, in["content"] = http.MethodPut, base64.StdEncoding.EncodeToString([]byte(content))
	}
	var out struct{}
	err = a.call(ctx, method, address, token, in, &out)
	if s := status(err); slices.Contains([]int{http.StatusNotFound, http.StatusForbidden, http.StatusConflict, http.StatusUnprocessableEntity}, s) {
		return input.Error("GitHub does not let the App write " + path + " to the branch " + branch + " (" + strconv.Itoa(s) +
			"): the branch must exist, and its rules must let the App write to it")
	}
	return err
}
