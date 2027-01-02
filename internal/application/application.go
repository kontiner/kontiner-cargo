// Package application keeps applications and deploys them. An application is
// one Box in Kontiner.
package application

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kontiner/kontiner-cargo/internal/database"
	"github.com/kontiner/kontiner-cargo/internal/input"
	"github.com/kontiner/kontiner-cargo/internal/kontiner"
	"github.com/kontiner/kontiner-cargo/internal/link"
	"github.com/kontiner/kontiner-cargo/internal/operation"
	"github.com/kontiner/kontiner-cargo/internal/store"
)

// ErrDeleting is the answer to a change of an application or database that is
// being deleted.
var ErrDeleting = errors.New("it is being deleted")

// Environment says where an application is.
type Environment struct{ Tenant, Project, Name string }

func (e Environment) valid() bool { return input.ValidName(e.Project) && input.ValidName(e.Name) }

func (e Environment) exists(ctx context.Context, db database.DB) error {
	exists := false
	if e.valid() {
		if err := db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM environments WHERE tenant = $1 AND project = $2 AND name = $3)",
			e.Tenant, e.Project, e.Name).Scan(&exists); err != nil {
			return err
		}
	}
	if !exists {
		return store.ErrNotFound
	}
	return nil
}

// target names an application for operations and the activity log.
func (e Environment) target(name string) string { return e.Project + "/" + e.Name + "/" + name }

// Settings are what can be changed of an application. They are used from the
// next deployment on.
type Settings struct {
	// Port is where the application listens, also given to it as PORT.
	Port int `json:"port"`
	// HealthPath must answer 2xx or 3xx before an instance gets requests.
	HealthPath string `json:"healthPath"`
	Replicas   int    `json:"replicas"`
	// The most that each replica may use. StorageMiB is for files that are
	// lost with the instance.
	CPUMillis  int `json:"cpuMillis"`
	MemoryMiB  int `json:"memoryMiB"`
	StorageMiB int `json:"storageMiB"`
	// VolumeGiB is the size of the volume, or 0 without one. It can only grow.
	// What is in it stays, also when the application is deleted.
	VolumeGiB int `json:"volumeGiB,omitempty"`
	// VolumePath is the directory of the volume. A template decides its own.
	VolumePath string `json:"volumePath,omitempty"`
	// Public gives the application a hostname that everyone can open.
	Public bool `json:"public"`
	// Stopped runs no replicas, also after a push. The rest stays, so that it
	// can go on.
	Stopped bool `json:"stopped"`
	// Callers are the applications of the same environment that may call it
	// inside the cluster, by name.
	Callers []string `json:"callers"`
}

// Defaults are the settings of an application that sets none.
var Defaults = Settings{Port: 8080, HealthPath: "/", Replicas: 1, CPUMillis: 500, MemoryMiB: 512, StorageMiB: 1024, Callers: []string{}}

var pathRE = regexp.MustCompile(`^/[A-Za-z0-9._~!$&'()*+,;=:@%/?-]{0,199}$`)

func between(name string, n, least, most int) error {
	if n < least || n > most {
		return input.Error(fmt.Sprintf("%s must be from %d to %d", name, least, most))
	}
	return nil
}

var volumePathRE = regexp.MustCompile(`^(/[A-Za-z0-9_-][A-Za-z0-9._-]*)+$`)

// systemDirectories cannot be the volume, or have it: a program does not start
// without what the image has there.
var systemDirectories = []string{"bin", "boot", "dev", "etc", "lib", "lib32", "lib64", "proc", "run", "sbin", "sys", "usr"}

// checkVolume is for an application with images of the customer.
func (s Settings) checkVolume() error {
	if s.VolumeGiB == 0 && s.VolumePath == "" {
		return nil
	}
	if s.VolumeGiB == 0 || s.VolumePath == "" {
		return input.Error("volumeGiB and volumePath go together")
	}
	if len(s.VolumePath) > 200 || !volumePathRE.MatchString(s.VolumePath) {
		return input.Error("volumePath must be a directory such as /app/data, with at most 200 characters")
	}
	// Many images have the program in /usr/src, or its pages in /usr/share.
	top, rest, _ := strings.Cut(s.VolumePath[1:], "/")
	if slices.Contains(systemDirectories, top) && (top != "usr" || !strings.HasPrefix(rest, "src/") && !strings.HasPrefix(rest, "share/")) {
		return input.Error("volumePath cannot be in /" + top + ", which the image needs")
	}
	if s.Replicas != 1 {
		return input.Error("replicas must be 1 with a volume")
	}
	return between("volumeGiB", s.VolumeGiB, 1, 1000)
}

func (s Settings) check() error {
	var path error
	if !pathRE.MatchString(s.HealthPath) {
		path = input.Error("healthPath must be a path such as /healthz, with at most 200 characters")
	}
	var callers error
	if s.Callers == nil { // null must not take away all of them
		callers = input.Error("callers must be a list of names, or [] for none")
	}
	return errors.Join(callers,
		// Containers have no capabilities, so they cannot use lower ports.
		between("port", s.Port, 1024, 65535), path,
		between("replicas", s.Replicas, 1, 10),
		between("cpuMillis", s.CPUMillis, 50, 8000),
		between("memoryMiB", s.MemoryMiB, 32, 16384),
		between("storageMiB", s.StorageMiB, 16, 20480))
}

// Application is one program of a customer.
type Application struct {
	Name string `json:"name"`
	// URL is empty without a domain, and unless the application is public. It
	// works from the next deployment on.
	URL string `json:"url,omitempty"`
	// CustomDomain is a hostname of the customer, such as shop.example.org. It
	// works besides URL, from the next deployment on, while the application is
	// public.
	CustomDomain string `json:"customDomain,omitempty"`
	// InternalURL is for the callers, and empty without any.
	InternalURL string `json:"internalUrl,omitempty"`
	Settings
	// AutomaticDeploys is false after a rollback, until it is turned on.
	AutomaticDeploys bool `json:"automaticDeploys"`
	// Template is the ID of what it was installed from. It is missing for images
	// of the customer.
	Template string `json:"template,omitempty"`
	// Deleting is true until its Box is gone.
	Deleting  bool      `json:"deleting,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	// Current is the last deployment that succeeded. If a later one failed,
	// Kontiner went back to this one.
	Current *Deployment `json:"current,omitempty"`

	box          string
	privateImage bool
	subdomain    string
	domain       string
	callers      []string // the Boxes of Callers
}

// Deployment is one version of an application.
type Deployment struct {
	ID    string `json:"id"`
	Image string `json:"image"`
	// State, Reason, and FinishedAt are those of the operation.
	State     operation.State `json:"state"`
	Reason    string          `json:"reason,omitempty"`
	Operation string          `json:"operation"`
	// RollbackTo is the deployment whose image a rollback uses again.
	RollbackTo string     `json:"rollbackTo,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

const (
	columns     = "name, port, health_path, replicas, cpu_millis, memory_mib, storage_mib, public, stopped, automatic_deploys, deleting, created_at, box, private_image, coalesce(subdomain, ''), coalesce((SELECT domain FROM apps_domain), ''), coalesce(custom_domain, ''), template, volume_gib, volume_path, " + callerNames + ", " + callerBoxes
	callerNames = `ARRAY(SELECT c.name FROM application_callers x JOIN applications c ON c.box = x.caller
		WHERE x.application = applications.box AND NOT c.deleting ORDER BY c.name COLLATE "C")`
	callerBoxes = `ARRAY(SELECT c.box FROM application_callers x JOIN applications c ON c.box = x.caller
		WHERE x.application = applications.box AND NOT c.deleting ORDER BY c.name COLLATE "C")`
	where = " WHERE tenant = $1 AND project = $2 AND environment = $3"

	deployments = `SELECT d.id, d.image, o.state, o.reason, d.operation, d.rollback_to, d.created_at, o.finished_at
		FROM deployments d JOIN operations o ON o.id = d.operation WHERE d.box = $1`
)

func scan(row pgx.CollectableRow) (Application, error) {
	var a Application
	err := row.Scan(&a.Name, &a.Port, &a.HealthPath, &a.Replicas, &a.CPUMillis, &a.MemoryMiB, &a.StorageMiB, &a.Public, &a.Stopped,
		&a.AutomaticDeploys, &a.Deleting, &a.CreatedAt, &a.box, &a.privateImage, &a.subdomain, &a.domain, &a.CustomDomain, &a.Template, &a.VolumeGiB, &a.VolumePath, &a.Callers, &a.callers)
	a.setURL()
	a.InternalURL = a.internalURL()
	return a, err
}

func one(ctx context.Context, db database.DB, sql string, args ...any) (Application, error) {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return Application{}, err
	}
	a, err := pgx.CollectExactlyOneRow(rows, scan)
	if errors.Is(err, pgx.ErrNoRows) {
		err = store.ErrNotFound
	}
	return a, err
}

func (a *Application) addCurrent(ctx context.Context, db database.DB) error {
	d, err := store.One[Deployment](ctx, db, deployments+" AND o.state = 'succeeded' ORDER BY d.seq DESC LIMIT 1", a.box)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	a.Current = &d
	return err
}

// newBox names a Box. An operator sees it, so it has the name that people know,
// or as much of that as fits.
func newBox(tenant, name string) string {
	const before = "cargo-"
	after := "-" + strings.ToLower(rand.Text()[:12])
	if most := kontiner.MaxName(tenant) - len(before) - len(after); len(name) > most {
		name = strings.TrimRight(name[:most], "-")
	}
	return before + name + after
}

// Create makes an application, if the quota has room for it. It runs nothing
// until it is deployed. db must be a transaction.
func Create(ctx context.Context, db database.DB, cluster *link.Cluster, e Environment, name string, s Settings, template string) (Application, error) {
	if !e.valid() {
		return Application{}, store.ErrNotFound
	}
	if err := prepare(template, &s); err != nil {
		return Application{}, err
	}
	if err := errors.Join(input.Name(name), s.check()); err != nil {
		return Application{}, err
	}
	box := newBox(e.Tenant, name)
	a, err := one(ctx, db, `INSERT INTO applications
			(tenant, project, environment, name, box, port, health_path, replicas, cpu_millis, memory_mib, storage_mib, public, stopped, template, volume_gib, volume_path)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16) RETURNING `+columns,
		e.Tenant, e.Project, e.Name, name, box, s.Port, s.HealthPath, s.Replicas, s.CPUMillis, s.MemoryMiB, s.StorageMiB, s.Public, s.Stopped, template, s.VolumeGiB, s.VolumePath)
	if err != nil {
		return a, store.Inserted(err)
	}
	if len(s.Callers) > 0 {
		if err := setCallers(ctx, db, e, name, box, s.Callers); err != nil {
			return a, err
		}
		if a, err = find(ctx, db, e, name, ""); err != nil {
			return a, err
		}
	}
	if err := fits(ctx, db, cluster, e.Tenant, box, a.need()); err != nil || !a.Public {
		return a, err
	}
	return giveSubdomain(ctx, db, e, a)
}

// List returns the applications of an environment, by name.
func List(ctx context.Context, db database.DB, e Environment) ([]Application, error) {
	if err := e.exists(ctx, db); err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, "SELECT "+columns+" FROM applications"+where+` ORDER BY name COLLATE "C"`, e.Tenant, e.Project, e.Name)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, scan)
	for i := range list {
		err = errors.Join(err, list[i].addCurrent(ctx, db))
	}
	return list, err
}

// Get returns an application.
func Get(ctx context.Context, db database.DB, e Environment, name string) (Application, error) {
	a, err := find(ctx, db, e, name, "")
	if err != nil {
		return a, err
	}
	return a, a.addCurrent(ctx, db)
}

// Box returns the name of the Box of an application in Kontiner.
func Box(ctx context.Context, db database.DB, e Environment, name string) (string, error) {
	a, err := find(ctx, db, e, name, "")
	return a.box, err
}

func find(ctx context.Context, db database.DB, e Environment, name, lock string) (Application, error) {
	if !e.valid() || !input.ValidName(name) {
		return Application{}, store.ErrNotFound
	}
	return one(ctx, db, "SELECT "+columns+" FROM applications"+where+" AND name = $4 "+lock, e.Tenant, e.Project, e.Name, name)
}

// forChange returns an application that nobody else changes until the end of
// the transaction, and that is not being deleted.
func forChange(ctx context.Context, tx pgx.Tx, e Environment, name string) (Application, error) {
	a, err := find(ctx, tx, e, name, "FOR NO KEY UPDATE")
	if err == nil && a.Deleting {
		err = ErrDeleting
	}
	return a, err
}

// LockForBuilds is Lock for an application that is to run images of a
// repository. One from a template cannot.
func LockForBuilds(ctx context.Context, tx pgx.Tx, e Environment, name string) (box string, err error) {
	a, err := forChange(ctx, tx, e, name)
	if err != nil {
		return "", err
	}
	return a.box, a.canBuild()
}

// Lock keeps others from changing an application until the end of the
// transaction, and returns the name of its Box.
func Lock(ctx context.Context, tx pgx.Tx, e Environment, name string) (box string, err error) {
	a, err := forChange(ctx, tx, e, name)
	return a.box, err
}

// Update changes the settings with change, which gets the ones of now.
func Update(ctx context.Context, tx pgx.Tx, cluster *link.Cluster, e Environment, name string, change func(*Settings) error) (Application, error) {
	a, err := forChange(ctx, tx, e, name)
	if err != nil {
		return a, err
	}
	s := a.Settings
	s.Callers = slices.Clone(s.Callers) // JSON would be read into the same memory
	if err := change(&s); err != nil {
		return a, err
	}
	if err := s.check(); err != nil {
		return a, err
	}
	if t, ok := findApplicationTemplate(a.Template); ok {
		if err := t.fits(s); err != nil {
			return a, err
		}
	} else if err := s.checkVolume(); err != nil {
		return a, err
	}
	if s.VolumeGiB < a.VolumeGiB {
		return a, input.Error(fmt.Sprintf("volumeGiB can only grow, and it is %d", a.VolumeGiB))
	}
	if next := s.need(); next != a.need() {
		if err := fits(ctx, tx, cluster, e.Tenant, a.box, next); err != nil {
			return a, err
		}
	}
	if !slices.Equal(s.Callers, a.Callers) {
		if err := setCallers(ctx, tx, e, name, a.box, s.Callers); err != nil {
			return a, err
		}
	}
	a, err = one(ctx, tx, `UPDATE applications SET port = $2, health_path = $3, replicas = $4, cpu_millis = $5,
			memory_mib = $6, storage_mib = $7, public = $8, stopped = $9, volume_gib = $10, volume_path = $11 WHERE box = $1 RETURNING `+columns,
		a.box, s.Port, s.HealthPath, s.Replicas, s.CPUMillis, s.MemoryMiB, s.StorageMiB, s.Public, s.Stopped, s.VolumeGiB, s.VolumePath)
	if err != nil {
		return a, err
	}
	if a.Public && a.subdomain == "" {
		if a, err = giveSubdomain(ctx, tx, e, a); err != nil {
			return a, err
		}
	}
	return a, a.addCurrent(ctx, tx)
}

// An image has a digest, so that it is the same on every node and after a
// rollback. The rest is what Kontiner accepts.
var imageRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.\-]*(:[0-9]+)?/[a-z0-9._/\-]+(:[A-Za-z0-9._\-]{1,128})?@sha256:[a-f0-9]{64}$`)

// Deploy starts a deployment of an image, or of the image of the last
// deployment if image is empty, such as to use new settings. The first one of an
// application from a template uses the image of that.
func Deploy(ctx context.Context, tx pgx.Tx, e Environment, name, image string) (Deployment, error) {
	a, err := forChange(ctx, tx, e, name)
	if err != nil {
		return Deployment{}, err
	}
	if image != "" {
		if err := a.canBuild(); err != nil {
			return Deployment{}, err
		}
	} else {
		if image, err = lastImage(ctx, tx, a); err != nil {
			return Deployment{}, err
		}
		if t, ok := findApplicationTemplate(a.Template); ok && image == "" {
			image = t.image
		}
		if image == "" {
			return Deployment{}, input.Error("image is missing: there is no earlier deployment to take it from")
		}
	}
	if len(image) > 500 || !imageRE.MatchString(image) {
		return Deployment{}, input.Error("image must be like registry.example.com/shop/web@sha256:DIGEST, with an optional tag before the @")
	}
	return deploy(ctx, tx, e, a, image, "")
}

// UsePrivateImages makes the deployments from now on pull with the PullSecret of
// the application. Call it before Deploy for an image that needs it.
func UsePrivateImages(ctx context.Context, tx pgx.Tx, e Environment, name string) error {
	a, err := forChange(ctx, tx, e, name)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE applications SET private_image = true WHERE box = $1", a.box)
	return err
}

func digest(image string) string {
	_, digest, _ := strings.Cut(image, "@")
	return digest
}

// lastImage returns the image of the last deployment, or "" if there is none.
// It can have failed, such as because of the setting that is changed now.
func lastImage(ctx context.Context, tx pgx.Tx, a Application) (image string, err error) {
	err = tx.QueryRow(ctx, "SELECT image FROM deployments WHERE box = $1 ORDER BY seq DESC LIMIT 1", a.box).Scan(&image)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return image, err
}

func deploy(ctx context.Context, tx pgx.Tx, e Environment, a Application, image, rollbackTo string) (Deployment, error) {
	vars, err := variables(ctx, tx, a.box)
	if err != nil {
		return Deployment{}, err
	}
	vars = slices.DeleteFunc(vars, func(v Variable) bool { return v.pending })
	manifest, err := manifest(a, image, vars)
	if err != nil {
		return Deployment{}, err
	}
	id := "dep_" + strings.ToLower(rand.Text())
	op, err := operation.Start(ctx, tx, e.Tenant, deployKind, e.target(a.Name), deployInput{id, new(a.need())})
	if err != nil {
		return Deployment{}, err
	}
	d := Deployment{ID: id, Image: image, State: op.State, Operation: op.ID, RollbackTo: rollbackTo}
	err = tx.QueryRow(ctx, "INSERT INTO deployments (id, box, image, manifest, operation, rollback_to) VALUES ($1, $2, $3, $4, $5, $6) RETURNING created_at",
		id, a.box, image, manifest, op.ID, rollbackTo).Scan(&d.CreatedAt)
	return d, err
}

// Deployments returns up to limit deployments of an application, the newest
// first. With before, only the ones older than that deployment.
func Deployments(ctx context.Context, db database.DB, e Environment, name, before string, limit int) ([]Deployment, error) {
	a, err := find(ctx, db, e, name, "")
	if err != nil {
		return nil, err
	}
	return store.Many[Deployment](ctx, db, deployments+` AND ($2 = '' OR d.seq < (SELECT seq FROM deployments WHERE box = $1 AND id = $2))
		ORDER BY d.seq DESC LIMIT $3`, a.box, before, limit)
}

var deploymentRE = regexp.MustCompile(`^dep_[a-z0-9]+$`)

// ValidDeploymentID reports whether id can be the ID of a deployment.
func ValidDeploymentID(id string) bool { return deploymentRE.MatchString(id) }

// GetDeployment returns a deployment of an application.
func GetDeployment(ctx context.Context, db database.DB, e Environment, name, id string) (Deployment, error) {
	a, err := find(ctx, db, e, name, "")
	if err != nil {
		return Deployment{}, err
	}
	if !ValidDeploymentID(id) {
		return Deployment{}, store.ErrNotFound
	}
	return store.One[Deployment](ctx, db, deployments+" AND d.id = $2", a.box, id)
}

// Delete starts deleting an application, after the deployments that wait. It
// can be started again if it failed. An application with a database is not
// empty: deleting its data must be a decision of its own.
func Delete(ctx context.Context, tx pgx.Tx, e Environment, name string) (operation.Operation, error) {
	a, err := forChange(ctx, tx, e, name)
	if errors.Is(err, ErrDeleting) {
		var active bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM operations WHERE tenant = $1 AND target = $2 AND kind = $3 AND finished_at IS NULL)",
			e.Tenant, e.target(name), deleteKind).Scan(&active); err != nil {
			return operation.Operation{}, err
		}
		if active {
			return operation.Operation{}, ErrDeleting
		}
	} else if err != nil {
		return operation.Operation{}, err
	}
	var databases bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM databases WHERE application = $1)", a.box).Scan(&databases); err != nil {
		return operation.Operation{}, err
	}
	if databases {
		return operation.Operation{}, store.ErrNotEmpty
	}
	if _, err := tx.Exec(ctx, "UPDATE applications SET deleting = true WHERE box = $1", a.box); err != nil {
		return operation.Operation{}, err
	}
	return operation.Start(ctx, tx, e.Tenant, deleteKind, e.target(name), deleteInput{a.box})
}
