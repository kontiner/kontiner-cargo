package application

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner/sdk"

	"github.com/kontiner/kontiner-cargo/internal/database"
	"github.com/kontiner/kontiner-cargo/internal/input"
	"github.com/kontiner/kontiner-cargo/internal/link"
	"github.com/kontiner/kontiner-cargo/internal/operation"
	"github.com/kontiner/kontiner-cargo/internal/seal"
	"github.com/kontiner/kontiner-cargo/internal/store"
)

// DatabaseSettings are what can be changed of a database.
type DatabaseSettings struct {
	// StorageGiB is the size of its volume, which can only grow.
	StorageGiB int `json:"storageGiB"`
	MemoryMiB  int `json:"memoryMiB"`
	CPUMillis  int `json:"cpuMillis"`
	// Stopped runs no instance. The data stays.
	Stopped bool `json:"stopped"`
}

// DatabaseDefaults are the settings of a database that sets none.
var DatabaseDefaults = DatabaseSettings{StorageGiB: 10, MemoryMiB: 512, CPUMillis: 500}

// DefaultVariable is what many frameworks read.
const DefaultVariable = "DATABASE_URL"

func (s DatabaseSettings) check() error {
	return errors.Join(
		between("storageGiB", s.StorageGiB, 1, 1000),
		between("memoryMiB", s.MemoryMiB, 256, 16384),
		between("cpuMillis", s.CPUMillis, 50, 8000))
}

// Database is an installed Template that one application uses.
type Database struct {
	Name string `json:"name"`
	// Template is the ID of what it is.
	Template string `json:"template"`
	DatabaseSettings
	Application string `json:"application"`
	// Variable has the connection string, in the application. Variables are all
	// that it gets, and begin with that one.
	Variable  string   `json:"variable"`
	Variables []string `json:"variables"`
	// Connected is true once the application gets the variable: from the
	// deployment on that starts when the database is ready.
	Connected bool `json:"connected"`
	Deleting  bool `json:"deleting,omitempty"`
	// State and Reason are those of the last operation: to make the database,
	// or to change or delete it.
	State     operation.State `json:"state"`
	Reason    string          `json:"reason,omitempty"`
	Operation string          `json:"operation"`
	CreatedAt time.Time       `json:"createdAt"`

	box, applicationBox string
}

const databases = `SELECT d.name, d.template, d.storage_gib, d.memory_mib, d.cpu_millis, d.stopped, a.name, d.variable, d.variables, d.connected, d.deleting,
		o.state, o.reason, d.operation, d.created_at, d.box, d.application
	FROM databases d JOIN applications a ON a.box = d.application JOIN operations o ON o.id = d.operation
	WHERE d.tenant = $1 AND d.project = $2 AND d.environment = $3`

func scanDatabase(row pgx.CollectableRow) (Database, error) {
	var d Database
	err := row.Scan(&d.Name, &d.Template, &d.StorageGiB, &d.MemoryMiB, &d.CPUMillis, &d.Stopped, &d.Application, &d.Variable, &d.Variables, &d.Connected, &d.Deleting,
		&d.State, &d.Reason, &d.Operation, &d.CreatedAt, &d.box, &d.applicationBox)
	return d, err
}

// databaseTarget names a database for operations. An application has no "/" in
// its name, so it is never the same.
func (e Environment) databaseTarget(name string) string { return e.target("databases/" + name) }

// Databases returns the databases of an environment, by name.
func Databases(ctx context.Context, db database.DB, e Environment) ([]Database, error) {
	if err := e.exists(ctx, db); err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, databases+` ORDER BY d.name COLLATE "C"`, e.Tenant, e.Project, e.Name)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanDatabase)
}

// GetDatabase returns a database.
func GetDatabase(ctx context.Context, db database.DB, e Environment, name string) (Database, error) {
	if !e.valid() || !input.ValidName(name) {
		return Database{}, store.ErrNotFound
	}
	rows, err := db.Query(ctx, databases+" AND d.name = $4", e.Tenant, e.Project, e.Name, name)
	if err != nil {
		return Database{}, err
	}
	d, err := pgx.CollectExactlyOneRow(rows, scanDatabase)
	if errors.Is(err, pgx.ErrNoRows) {
		err = store.ErrNotFound
	}
	return d, err
}

// CreateDatabase starts to make a database for an application of the same
// environment. Once it is ready the application gets the connection string,
// and is deployed again if it was deployed before. With a key, the password can
// be read again with Credentials.
func CreateDatabase(ctx context.Context, tx pgx.Tx, cluster *link.Cluster, key *seal.Key, e Environment, name, template, application, variable string, s DatabaseSettings) (Database, error) {
	if !e.valid() {
		return Database{}, store.ErrNotFound
	}
	if err := errors.Join(input.Name(name), s.check()); err != nil {
		return Database{}, err
	}
	t, ok := findTemplate(template)
	if !ok {
		return Database{}, input.Error("template must be the ID of one in /v1/templates")
	}
	if err := t.fits(s); err != nil {
		return Database{}, err
	}
	if !input.ValidName(application) {
		return Database{}, input.Error("application must be the name of an application in this environment")
	}
	a, err := forChange(ctx, tx, e, application)
	if errors.Is(err, store.ErrNotFound) {
		// The environment can be missing too: then this is not about input.
		if err := e.exists(ctx, tx); err != nil {
			return Database{}, err
		}
		return Database{}, input.Error("there is no application " + application + " in this environment")
	}
	if err != nil {
		return Database{}, err
	}

	box := newBox(e.Tenant, name)
	password := strings.ToLower(rand.Text())
	url := t.connection(box, password)
	list, err := variables(ctx, tx, a.box)
	if err != nil {
		return Database{}, err
	}
	now := map[string]Variable{}
	for _, v := range list {
		now[v.Name] = v
	}
	if variable == "" {
		variable = t.Variable
		if _, taken := now[variable]; taken {
			variable = strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + "_URL"
		}
	}
	if _, taken := now[variable]; taken {
		return Database{}, input.Error("the application has a variable " + variable + ": remove it, or choose another name with variable")
	}
	if _, _, err := checkChange(now, []SetVariable{{Name: variable, Value: &url, Secret: new(true)}}, nil); err != nil {
		return Database{}, fmt.Errorf("variable: %w", err)
	}

	op, err := startDatabase(ctx, tx, e, t, name, box, a.box, s)
	if err != nil {
		return Database{}, err
	}
	// All or only the first: a mix of the variables of two databases would be
	// wrong in a way that is hard to see.
	creds := t.credentials(box, variable, password)
	if slices.ContainsFunc(creds, func(c Credential) bool { _, taken := now[c.Name]; return taken }) || len(now)+len(creds) > maxVariables {
		creds = creds[:1]
	}
	values, names, size := map[string][]byte{}, []string{}, 0
	for _, c := range creds {
		values[c.Name] = []byte(*c.Value)
		names = append(names, c.Name)
		size += len(*c.Value)
	}
	var sealed []byte
	if key != nil {
		sealed = key.Seal(password, box)
	}
	ref := newSecret()
	if _, err := tx.Exec(ctx, `INSERT INTO databases (box, tenant, project, environment, name, template, application, variable, secret, secret_size,
			storage_gib, memory_mib, cpu_millis, stopped, operation, variables, sealed_password)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)`,
		box, e.Tenant, e.Project, e.Name, name, t.ID, a.box, variable, ref, size, s.StorageGiB, s.MemoryMiB, s.CPUMillis, s.Stopped, op, names, sealed); err != nil {
		return Database{}, store.Inserted(err)
	}
	if err := fits(ctx, tx, cluster, e.Tenant, box, s.need()); err != nil {
		return Database{}, err
	}
	// Last, so that hardly anything can fail after it.
	tenant, err := cluster.Tenant(ctx, tx, e.Tenant)
	if err != nil {
		return Database{}, err
	}
	if _, err := tenant.PutSecret(ctx, a.box, ref, sdk.SecretUpdate{Values: values}); err != nil {
		return Database{}, err
	}
	if _, err := tenant.PutSecret(ctx, box, credentials, sdk.SecretUpdate{Values: map[string][]byte{"password": []byte(password)}}); err != nil {
		return Database{}, err
	}
	return GetDatabase(ctx, tx, e, name)
}

// Credentials returns the variables that the application gets for a database,
// with their values. Those that hold the password have none if it was not kept.
func Credentials(ctx context.Context, db database.DB, key *seal.Key, e Environment, name string) ([]Credential, error) {
	d, err := GetDatabase(ctx, db, e, name)
	if err != nil {
		return nil, err
	}
	t, ok := findTemplate(d.Template)
	if !ok {
		return nil, fmt.Errorf("no template %q", d.Template)
	}
	var sealed []byte
	if err := db.QueryRow(ctx, "SELECT sealed_password FROM databases WHERE box = $1", d.box).Scan(&sealed); err != nil {
		return nil, err
	}
	password := ""
	if sealed != nil && key != nil {
		if password, err = key.Open(sealed, d.box); err != nil {
			return nil, fmt.Errorf("the password of a database: %w", err)
		}
	}
	return slices.DeleteFunc(t.credentials(d.box, d.Variable, password), func(c Credential) bool {
		return !slices.Contains(d.Variables, c.Name)
	}), nil
}

// startDatabase starts the operation that brings the Box of a database to
// these settings.
func startDatabase(ctx context.Context, tx pgx.Tx, e Environment, t Template, name, box, application string, s DatabaseSettings) (id string, err error) {
	m, err := databaseManifest(e, t, box, application, s)
	if err != nil {
		return "", err
	}
	op, err := operation.Start(ctx, tx, e.Tenant, databaseKind, e.databaseTarget(name), databaseInput{box, m, new(s.need())})
	return op.ID, err
}

// databaseForChange returns a database that nobody else changes until the end
// of the transaction. It locks the application first, as everything does.
func databaseForChange(ctx context.Context, tx pgx.Tx, e Environment, name string) (Database, error) {
	d, err := GetDatabase(ctx, tx, e, name)
	if err != nil {
		return d, err
	}
	if _, err := tx.Exec(ctx, "SELECT FROM applications WHERE box = $1 FOR NO KEY UPDATE", d.applicationBox); err != nil {
		return d, err
	}
	d, err = GetDatabase(ctx, tx, e, name) // it can have changed while this waited
	if err == nil && d.Deleting {
		err = ErrDeleting
	}
	return d, err
}

// UpdateDatabase changes the settings with change, which gets the ones of now.
// Without a change it tries again, such as after it failed.
func UpdateDatabase(ctx context.Context, tx pgx.Tx, cluster *link.Cluster, e Environment, name string, change func(*DatabaseSettings) error) (Database, error) {
	d, err := databaseForChange(ctx, tx, e, name)
	if err != nil {
		return d, err
	}
	s := d.DatabaseSettings
	if err := change(&s); err != nil {
		return d, err
	}
	if err := s.check(); err != nil {
		return d, err
	}
	t, ok := findTemplate(d.Template)
	if !ok {
		return d, fmt.Errorf("no template %q", d.Template)
	}
	if err := t.fits(s); err != nil {
		return d, err
	}
	if s.StorageGiB < d.StorageGiB {
		return d, input.Error(fmt.Sprintf("storageGiB can only grow, and it is %d", d.StorageGiB))
	}
	if s.need() != d.need() {
		if err := fits(ctx, tx, cluster, e.Tenant, d.box, s.need()); err != nil {
			return d, err
		}
	}
	op, err := startDatabase(ctx, tx, e, t, name, d.box, d.applicationBox, s)
	if err != nil {
		return d, err
	}
	if _, err := tx.Exec(ctx, "UPDATE databases SET storage_gib = $2, memory_mib = $3, cpu_millis = $4, stopped = $5, operation = $6 WHERE box = $1",
		d.box, s.StorageGiB, s.MemoryMiB, s.CPUMillis, s.Stopped, op); err != nil {
		return d, err
	}
	return GetDatabase(ctx, tx, e, name)
}

// DeleteDatabase starts to delete a database, and takes the variable from the
// application, which is deployed again. It can be started again if it failed.
// The volume stays: see left_volumes.
func DeleteDatabase(ctx context.Context, tx pgx.Tx, e Environment, name string) (operation.Operation, error) {
	d, err := databaseForChange(ctx, tx, e, name)
	if errors.Is(err, ErrDeleting) && d.State != operation.Failed {
		return operation.Operation{}, err
	}
	if err != nil && !errors.Is(err, ErrDeleting) {
		return operation.Operation{}, err
	}
	op, err := operation.Start(ctx, tx, e.Tenant, databaseDeleteKind, e.databaseTarget(name), deleteInput{d.box})
	if err != nil {
		return op, err
	}
	if _, err := tx.Exec(ctx, "UPDATE databases SET deleting = true, connected = false, operation = $2 WHERE box = $1", d.box, op.ID); err != nil {
		return op, err
	}
	if d.Connected {
		_, err = deployAgain(ctx, tx, d.applicationBox)
	}
	return op, err
}

// deployAgain deploys the last image of an application with the variables of
// now, if it was deployed before.
func deployAgain(ctx context.Context, tx pgx.Tx, box string) (*Deployment, error) {
	a, err := one(ctx, tx, "SELECT "+columns+" FROM applications WHERE box = $1", box)
	if err != nil {
		return nil, err
	}
	image, err := lastImage(ctx, tx, a)
	if err != nil || image == "" {
		return nil, err
	}
	var e Environment
	if err := tx.QueryRow(ctx, "SELECT tenant, project, environment FROM applications WHERE box = $1", box).Scan(&e.Tenant, &e.Project, &e.Name); err != nil {
		return nil, err
	}
	d, err := deploy(ctx, tx, e, a, image, "")
	return &d, err
}

// connect gives an application the variable of a database that is ready. It
// is safe to repeat.
func (h handler) connect(ctx context.Context, box string) error {
	return pgx.BeginFunc(ctx, h.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT FROM applications WHERE box = (SELECT application FROM databases WHERE box = $1) FOR NO KEY UPDATE", box); err != nil {
			return err
		}
		var application string
		err := tx.QueryRow(ctx, "UPDATE databases SET connected = true WHERE box = $1 AND NOT connected AND NOT deleting RETURNING application",
			box).Scan(&application)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // it was connected before, or is not wanted any more
		}
		if err != nil {
			return err
		}
		_, err = deployAgain(ctx, tx, application)
		return err
	})
}
