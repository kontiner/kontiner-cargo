package github

import (
	"context"
	_ "embed" // for the workflow
	"encoding/base64"
	"encoding/json"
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
	// PullRequest is the address of the pull request with the workflow, until
	// it is merged. It is empty if the workflow could be committed.
	PullRequest string `json:"pullRequest,omitempty"`
	// PullRequestDeclined says that it was closed without being merged.
	PullRequestDeclined bool `json:"pullRequestDeclined,omitempty"`
}

const sourceColumns = "installation, repository, branch, directory, workflow, connected_at, pull_request, pull_request_declined"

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

// Connect writes the workflow to a repository, which starts the first build. If
// the rules of the branch forbid that, it opens a pull request with it instead,
// and the first build starts when the customer merges that.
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
	pull := ""
	content := Workflow(t, cargo, branch, directory)
	err = a.write(ctx, token, r.FullName, branch, t.path(), content, commitMessage)
	if no := (refusedError{}); errors.As(err, &no) {
		pull, err = a.propose(ctx, installation, r, branch, t.path(), content, no)
	}
	if err != nil {
		return Source{}, err
	}
	after, err := store.One[Source](ctx, tx, `INSERT INTO sources (box, tenant, installation, repository_id, repository, branch, directory, workflow, pull_request)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (box) DO UPDATE SET installation = $3, repository_id = $4, repository = $5, branch = $6, directory = $7, workflow = $8, connected_at = now(),
			pull_request = $9, pull_request_declined = false
		RETURNING `+sourceColumns, t.Box, t.Tenant, installation, r.ID, r.FullName, branch, directory, t.path(), pull)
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
	if err == nil && s.PullRequest != "" {
		// This closes the pull request too. If it fails, the customer can do it.
		_ = a.call(ctx, http.MethodDelete, a.API+"/repos/"+s.Repository+"/git/refs/heads/"+pullBranch(s.Workflow, s.Branch), token, nil, nil)
	}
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

const commitMessage = "Deploy with Kontiner Cargo"

// pullBranch is the branch for the pull request with a workflow. Each branch
// that an application can be built from has another.
func pullBranch(workflow, branch string) string {
	name := strings.TrimSuffix(strings.TrimPrefix(workflow, ".github/workflows/kontiner-cargo."), ".yml")
	return "kontiner-cargo/" + name + "/" + branch
}

// propose opens a pull request with the workflow, or renews the one that is
// open, and returns its address. no is why it could not be committed.
func (a *App) propose(ctx context.Context, installation int64, r remoteRepository, branch, path, content string, no refusedError) (string, error) {
	address := a.API + "/repos/" + r.FullName
	// Only now, so that other branches work without the permission for this.
	token, err := a.installationToken(ctx, installation, map[string]string{"contents": "write", "workflows": "write", "pull_requests": "write"}, r.ID)
	if s := status(err); s == http.StatusNotFound || s == http.StatusUnprocessableEntity || s == http.StatusForbidden {
		return "", input.Error(no.Error() + ". Kontiner Cargo can open a pull request instead, if the customer accepts that permission of the App on GitHub")
	}
	if err != nil {
		return "", err
	}
	var base struct{ Object struct{ Sha string } }
	err = a.call(ctx, http.MethodGet, address+"/git/ref/heads/"+branch, token, nil, &base)
	if status(err) == http.StatusNotFound {
		return "", no // there is no such branch
	}
	if err != nil {
		return "", err
	}

	own := pullBranch(path, branch)
	owner, _, _ := strings.Cut(r.FullName, "/")
	type pull struct {
		Address string `json:"html_url"`
	}
	var open []pull
	if err := a.call(ctx, http.MethodGet, address+"/pulls?"+url.Values{"state": {"open"}, "head": {owner + ":" + own}, "base": {branch}}.Encode(), token, nil, &open); err != nil {
		return "", err
	}
	// It may have rules for every branch, or allow no pull requests of an App.
	refused := func(err error) error {
		if s := status(err); s == http.StatusNotFound || s == http.StatusForbidden || s == http.StatusConflict || s == http.StatusUnprocessableEntity {
			return input.Error(no.Error() + ". A pull request could not be opened either (" + strconv.Itoa(s) + ")")
		}
		return err
	}
	if len(open) == 0 {
		err := a.call(ctx, http.MethodPost, address+"/git/refs", token, map[string]string{"ref": "refs/heads/" + own, "sha": base.Object.Sha}, nil)
		if status(err) == http.StatusUnprocessableEntity { // left from an earlier pull request
			err = a.call(ctx, http.MethodPatch, address+"/git/refs/heads/"+own, token, map[string]any{"sha": base.Object.Sha, "force": true}, nil)
		}
		if err != nil {
			return "", refused(err)
		}
	}
	if err := a.write(ctx, token, r.FullName, own, path, content, commitMessage); err != nil {
		return "", err
	}
	if len(open) > 0 {
		return open[0].Address, nil
	}
	var made pull
	err = a.call(ctx, http.MethodPost, address+"/pulls", token, map[string]string{"title": commitMessage, "head": own, "base": branch,
		"body": "This adds the workflow that builds this repository and deploys it with Kontiner Cargo. The rules of `" + branch +
			"` do not let it be committed directly.\n\n**Merge this to start the first build.** After that, every push to `" + branch + "` is built and deployed."}, &made)
	return made.Address, refused(err)
}

// receivePull notes that a pull request with a workflow was merged or declined.
func receivePull(ctx context.Context, tx pgx.Tx, body []byte) error {
	var in struct {
		Action string
		Pull   struct {
			Address string `json:"html_url"`
			Merged  bool
		} `json:"pull_request"`
		Repository struct{ ID int64 }
	}
	if err := json.Unmarshal(body, &in); err != nil || in.Pull.Address == "" || in.Repository.ID == 0 {
		return input.Error("the body is not an event of a pull request")
	}
	if in.Action != "closed" && in.Action != "reopened" {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE sources SET pull_request = CASE WHEN $3 THEN '' ELSE pull_request END, pull_request_declined = $4
		WHERE repository_id = $1 AND pull_request = $2`, in.Repository.ID, in.Pull.Address, in.Pull.Merged, in.Action == "closed" && !in.Pull.Merged)
	return err
}

// refusedError says that GitHub does not let the App change a branch.
type refusedError struct{ error }

func (e refusedError) Unwrap() error { return e.error }

// write makes a file the same as content, or deletes it if that is empty. It
// leaves a file alone that was not made here. If GitHub does not allow it, the
// error is a refusedError.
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
		return refusedError{input.Error("GitHub does not let the App write " + path + " to the branch " + branch + " (" + strconv.Itoa(s) +
			"): the branch must exist, and its rules must let the App write to it")}
	}
	return err
}
