// Package build follows the builds of applications on GitHub, and deploys what
// they push.
package build

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/savana-id/kontiner-cargo/internal/activity"
	"github.com/savana-id/kontiner-cargo/internal/application"
	"github.com/savana-id/kontiner-cargo/internal/database"
	"github.com/savana-id/kontiner-cargo/internal/github"
	"github.com/savana-id/kontiner-cargo/internal/input"
	"github.com/savana-id/kontiner-cargo/internal/registry"
)

// State of a build.
type State string

// States. The last three are final.
const (
	Queued    State = "queued"
	Running   State = "running"
	Succeeded State = "succeeded"
	Failed    State = "failed"
	Cancelled State = "cancelled"
)

// Build is a run of the workflow of an application.
type Build struct {
	ID string `json:"id"`
	// Attempt is more than 1 if somebody started the run again.
	Attempt int    `json:"attempt"`
	Commit  string `json:"commit"`
	Title   string `json:"title"`
	State   State  `json:"state"`
	Reason  string `json:"reason,omitempty"`
	// URL is the page on GitHub with the log.
	URL string `json:"url"`
	// Image is what it pushed.
	Image      string     `json:"image,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	// Deployment is missing if the image was not deployed because of this
	// build, such as while automatic deploys are off.
	Deployment *application.Deployment `json:"deployment,omitempty"`
	// NotDeployed says why.
	NotDeployed string `json:"notDeployed,omitempty"`
}

// List returns up to limit builds of an application, the newest first. With
// before, only the ones older than that build.
func List(ctx context.Context, db database.DB, e application.Environment, name string, before int64, limit int) ([]Build, error) {
	box, err := application.Box(ctx, db, e, name)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, `SELECT run, attempt, commit, title, state, reason, url, image, created_at, finished_at, not_deployed, deployment FROM builds
		WHERE box = $1 AND ($2 = 0 OR seq < (SELECT seq FROM builds WHERE box = $1 AND run = $2)) ORDER BY seq DESC LIMIT $3`, box, before, limit)
	if err != nil {
		return nil, err
	}
	var deployments []string
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Build, error) {
		var b Build
		var run int64
		var deployment string
		err := row.Scan(&run, &b.Attempt, &b.Commit, &b.Title, &b.State, &b.Reason, &b.URL, &b.Image, &b.CreatedAt, &b.FinishedAt, &b.NotDeployed, &deployment)
		b.ID = strconv.FormatInt(run, 10)
		deployments = append(deployments, deployment)
		return b, err
	})
	if err != nil {
		return nil, err
	}
	for i, id := range deployments {
		if id == "" {
			continue
		}
		d, err := application.GetDeployment(ctx, db, e, name, id)
		if err != nil {
			return nil, err
		}
		list[i].Deployment = &d
	}
	return list, nil
}

// row is a build as it is stored.
type row struct {
	box, tenant              string
	installation, repository int64
	name                     string // of the repository
	run                      github.Run
}

// title is a commit message of a customer, so it can have anything.
func title(s string) string {
	s, _, _ = strings.Cut(strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "�"), "\n")
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200])
	}
	return s
}

// save stores what GitHub says about a run. What it said can arrive in another
// order, so a run never goes back.
func save(ctx context.Context, db database.DB, r row) error {
	state, reason := Queued, ""
	switch {
	case r.run.Status == "completed" && r.run.Conclusion == "success":
		state = Succeeded
	case r.run.Status == "completed" && (r.run.Conclusion == "cancelled" || r.run.Conclusion == "skipped"):
		state = Cancelled
	case r.run.Status == "completed":
		state, reason = Failed, "GitHub says: "+r.run.Conclusion
	case r.run.Status == "in_progress":
		state = Running
	}
	var finished *time.Time
	if r.run.Status == "completed" {
		finished = &r.run.UpdatedAt
	}
	_, err := db.Exec(ctx, `INSERT INTO builds AS b
			(box, run, attempt, installation, repository_id, repository, commit, title, url, state, reason, created_at, finished_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		ON CONFLICT (box, run) DO UPDATE SET attempt = $3, commit = $7, title = $8, url = $9, state = $10, reason = $11, finished_at = $13, heard_at = now(),
			image = CASE WHEN b.attempt = $3 THEN b.image ELSE '' END,
			deployment = CASE WHEN b.attempt = $3 THEN b.deployment ELSE '' END,
			not_deployed = CASE WHEN b.attempt = $3 THEN b.not_deployed ELSE '' END
		WHERE b.attempt < $3 OR b.attempt = $3 AND (b.finished_at IS NULL OR $13 IS NOT NULL) AND NOT (b.state = 'running' AND $10 = 'queued')`,
		r.box, r.run.ID, r.run.Attempt, r.installation, r.repository, r.name, r.run.Commit, title(r.run.Title), r.run.URL, string(state), reason,
		r.run.CreatedAt, finished)
	return err
}

// Receive stores what the webhook workflow_run says, if the run is of a
// workflow that builds an application. The signature is already checked.
func Receive(ctx context.Context, tx pgx.Tx, body []byte) error {
	var e github.RunEvent
	if err := json.Unmarshal(body, &e); err != nil || e.Run.ID <= 0 || e.Run.Attempt <= 0 {
		return input.Error("the event cannot be read")
	}
	path, _, _ := strings.Cut(e.Run.Path, "@")
	r := row{installation: e.Installation.ID, repository: e.Repository.ID, name: e.Repository.FullName, run: e.Run}
	err := tx.QueryRow(ctx, `SELECT s.box FROM sources s JOIN github_installations i ON i.id = s.installation AND i.tenant = s.tenant
		WHERE i.id = $1 AND s.repository_id = $2 AND s.branch = $3 AND s.workflow = $4 FOR KEY SHARE OF s`,
		r.installation, r.repository, e.Run.Branch, path).Scan(&r.box)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // another workflow of the customer
	}
	if err != nil {
		return err
	}
	return save(ctx, tx, r)
}

var digestRE = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

// Pushed is the answer to a build that pushed its image.
type Pushed struct {
	Image       string                  `json:"image"`
	Deployment  *application.Deployment `json:"deployment,omitempty"`
	NotDeployed string                  `json:"notDeployed,omitempty"`
}

// Variables returns the variables for a build that starts.
func Variables(ctx context.Context, db *pgxpool.Pool, app *github.App, images *registry.Registry, token string) ([]application.BuildVariable, error) {
	b, err := app.Verify(ctx, token, images.Audience())
	if err != nil {
		return nil, err
	}
	_, tenant, err := app.Owner(ctx, db, b)
	if err != nil {
		return nil, err
	}
	t, err := github.BuiltBy(ctx, db, tenant, b)
	if err != nil {
		return nil, err
	}
	return application.BuildVariables(ctx, db, t.Box)
}

// Reasons not to deploy an image.
const (
	deploysOff = "Automatic deploys were off."
	notNewest  = "Its commit was not the newest of the branch any more."
)

// Finish deploys the image that a build pushed, unless automatic deploys are
// off, or the branch has a newer commit: then an old run that is started again,
// or that ends late, would replace a newer release. The token of GitHub Actions says which build it is. To send it again
// deploys nothing new.
func Finish(ctx context.Context, db *pgxpool.Pool, app *github.App, images *registry.Registry, token, digest string) (Pushed, error) {
	b, err := app.Verify(ctx, token, images.Audience())
	if err != nil {
		return Pushed{}, err
	}
	run, err := strconv.ParseInt(b.Run, 10, 64)
	if err != nil || run <= 0 || b.Attempt <= 0 {
		return Pushed{}, github.ErrInvalidToken
	}
	if !digestRE.MatchString(digest) {
		return Pushed{}, input.Error("digest must be like sha256:DIGEST")
	}
	installation, tenant, err := app.Owner(ctx, db, b)
	if err != nil {
		return Pushed{}, err
	}
	var out Pushed
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		t, err := github.BuiltBy(ctx, tx, tenant, b)
		if err != nil {
			return err
		}
		e := application.Environment{Tenant: tenant, Project: t.Project, Name: t.Environment}
		if _, err := application.Lock(ctx, tx, e, t.Application); err != nil {
			return err
		}
		// The webhook can come later, or never.
		if _, err := tx.Exec(ctx, `INSERT INTO builds AS b (box, run, attempt, installation, repository_id, repository, commit, title, url, state)
			VALUES ($1, $2, $3, $4, $5, $6, $7, '', $8, 'running')
			ON CONFLICT (box, run) DO UPDATE SET attempt = $3, state = 'running', reason = '', finished_at = NULL, image = '', deployment = '', not_deployed = '', heard_at = now()
			WHERE b.attempt < $3`,
			t.Box, run, b.Attempt, installation, b.RepositoryID, b.Repository, b.Commit, app.Web+"/"+b.Repository+"/actions/runs/"+b.Run); err != nil {
			return err
		}
		var attempt int
		var deployment string
		if err := tx.QueryRow(ctx, "SELECT attempt, image, deployment, not_deployed FROM builds WHERE box = $1 AND run = $2 FOR UPDATE", t.Box, run).
			Scan(&attempt, &out.Image, &deployment, &out.NotDeployed); err != nil {
			return err
		}
		if attempt > b.Attempt {
			return input.Error("this run was started again")
		}
		if out.Image != "" { // sent again
			if deployment != "" {
				d, err := application.GetDeployment(ctx, tx, e, t.Application, deployment)
				out.Deployment = &d
				return err
			}
			return nil
		}

		out.Image = images.Image(t, b.Commit, digest)
		a, err := application.Get(ctx, tx, e, t.Application)
		if err != nil {
			return err
		}
		// While the application is locked, so that builds do this one by one. A
		// commit that comes later has a build of its own, which deploys after
		// this one.
		head := ""
		if a.AutomaticDeploys {
			if head, err = app.Head(ctx, installation, b); err != nil {
				return err
			}
		}
		switch {
		case !a.AutomaticDeploys:
			out.NotDeployed = deploysOff
		case head == "" || head != b.Commit:
			out.NotDeployed = notNewest
		default:
			if err := application.UsePrivateImages(ctx, tx, e, t.Application); err != nil {
				return err
			}
			d, err := application.Deploy(ctx, tx, e, t.Application, out.Image)
			if err != nil {
				return err
			}
			out.Deployment, deployment = &d, d.ID
			if err := activity.Record(ctx, tx, activity.Entry{Tenant: tenant, Action: "application.deploy",
				Target: t.Project + "/" + t.Environment + "/" + t.Application, User: "GitHub Actions, run " + b.Run}); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, "UPDATE builds SET image = $3, deployment = $4, not_deployed = $5 WHERE box = $1 AND run = $2", t.Box, run, out.Image, deployment, out.NotDeployed)
		return err
	})
	return out, err
}

const (
	// quiet is after how long without a webhook GitHub is asked.
	quiet = 10 * time.Minute
	// lost is after how long a build ends here that GitHub does not know. The
	// workflow runs for an hour at most.
	lost = 2 * time.Hour
)

// Watch asks GitHub for builds whose webhook did not come, until ctx ends.
func Watch(ctx context.Context, db *pgxpool.Pool, log *slog.Logger, app *github.App) {
	for {
		if err := Check(ctx, db, app); err != nil && ctx.Err() == nil {
			log.Warn("cannot ask GitHub for builds", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}

// Check does this once.
func Check(ctx context.Context, db *pgxpool.Pool, app *github.App) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	rows, err := db.Query(ctx, `UPDATE builds b SET heard_at = now() FROM applications a WHERE a.box = b.box AND b.seq IN (
			SELECT seq FROM builds WHERE finished_at IS NULL AND heard_at < now() - $1::interval ORDER BY heard_at LIMIT 20 FOR UPDATE SKIP LOCKED)
		RETURNING b.box, a.tenant, b.installation, b.repository_id, b.repository, b.run`, quiet)
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, func(c pgx.CollectableRow) (r row, err error) {
		return r, c.Scan(&r.box, &r.tenant, &r.installation, &r.repository, &r.name, &r.run.ID)
	})
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range list {
		run, err := app.GetRun(ctx, db, r.tenant, r.installation, r.repository, r.name, r.run.ID)
		switch {
		case errors.Is(err, github.ErrNotLinked):
			_, err = db.Exec(ctx, `UPDATE builds SET finished_at = now(), state = CASE WHEN image = '' THEN 'failed' ELSE 'succeeded' END,
					reason = CASE WHEN image = '' THEN 'GitHub does not say how it ended' ELSE '' END
				WHERE box = $1 AND run = $2 AND finished_at IS NULL AND created_at < now() - $3::interval`, r.box, r.run.ID, lost)
		case err == nil && run.ID == r.run.ID && run.Attempt > 0:
			r.run = run
			err = save(ctx, db, r)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
