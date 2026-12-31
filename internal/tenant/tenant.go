// Package tenant keeps tenants, their projects, and the environments of those.
package tenant

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/savana-id/kontiner-cargo/internal/auth"
	"github.com/savana-id/kontiner-cargo/internal/database"
	"github.com/savana-id/kontiner-cargo/internal/input"
)

// Errors, beside auth.ErrNotFound.
var (
	ErrExists   = errors.New("the name is taken")
	ErrNotEmpty = errors.New("it is not empty")
)

// Tenant is a customer.
type Tenant struct {
	Name        string    `json:"name"`
	DisplayName string    `json:"displayName,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
}

// Project groups the environments of one product.
type Project struct {
	Name        string    `json:"name"`
	DisplayName string    `json:"displayName,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
}

// Environment holds applications that may reach each other, such as
// production.
type Environment struct {
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
}

// one runs a query for one row. No row is ErrNotFound.
func one[T any](ctx context.Context, db database.DB, sql string, args ...any) (T, error) {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		var none T
		return none, err
	}
	v, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[T])
	if errors.Is(err, pgx.ErrNoRows) {
		err = auth.ErrNotFound
	}
	return v, err
}

func many[T any](ctx context.Context, db database.DB, sql string, args ...any) ([]T, error) {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[T])
}

const (
	uniqueViolation     = "23505"
	foreignKeyViolation = "23503"
)

func violates(err error, code string) bool {
	var e *pgconn.PgError
	return errors.As(err, &e) && e.Code == code
}

// inserted explains the error of an INSERT. A missing parent can also be one
// that was deleted a moment ago.
func inserted(err error) error {
	switch {
	case violates(err, uniqueViolation):
		return ErrExists
	case violates(err, foreignKeyViolation):
		return auth.ErrNotFound
	}
	return err
}

func deleted(tag pgconn.CommandTag, err error) error {
	switch {
	case violates(err, foreignKeyViolation):
		return ErrNotEmpty
	case err == nil && tag.RowsAffected() == 0:
		return auth.ErrNotFound
	}
	return err
}

// Create makes a tenant. db must be a transaction.
func Create(ctx context.Context, db database.DB, name, displayName string) (Tenant, error) {
	if err := errors.Join(input.Name(name), input.Text("displayName", displayName)); err != nil {
		return Tenant{}, err
	}
	if name == "default" {
		return Tenant{}, input.Error("default is the tenant of Kontiner for Boxes that belong to no customer; choose another name")
	}
	if _, err := db.Exec(ctx, "INSERT INTO tenant_names (name) VALUES ($1)", name); err != nil {
		return Tenant{}, inserted(err)
	}
	return one[Tenant](ctx, db, `INSERT INTO tenants (name, display_name) VALUES ($1, $2)
		RETURNING name, display_name, created_at`, name, displayName)
}

// List returns up to limit tenants by name, those after the given one.
func List(ctx context.Context, db database.DB, after string, limit int) ([]Tenant, error) {
	return many[Tenant](ctx, db, `SELECT name, display_name, created_at FROM tenants
		WHERE name COLLATE "C" > $1 ORDER BY name COLLATE "C" LIMIT $2`, after, limit)
}

// Get returns a tenant.
func Get(ctx context.Context, db database.DB, name string) (Tenant, error) {
	return one[Tenant](ctx, db, "SELECT name, display_name, created_at FROM tenants WHERE name = $1", name)
}

// Update changes the display name of a tenant.
func Update(ctx context.Context, db database.DB, name, displayName string) (Tenant, error) {
	if err := input.Text("displayName", displayName); err != nil {
		return Tenant{}, err
	}
	return one[Tenant](ctx, db, `UPDATE tenants SET display_name = $2 WHERE name = $1
		RETURNING name, display_name, created_at`, name, displayName)
}

// Delete deletes a tenant without projects and without work that runs, and
// its keys and finished operations. db must be a
// transaction.
func Delete(ctx context.Context, db database.DB, name string) error {
	if _, err := db.Exec(ctx, "DELETE FROM api_keys WHERE tenant = $1", name); err != nil {
		return err
	}
	if _, err := db.Exec(ctx, "DELETE FROM operations WHERE tenant = $1 AND finished_at IS NOT NULL", name); err != nil {
		return err
	}
	return deleted(db.Exec(ctx, "DELETE FROM tenants WHERE name = $1", name))
}

// CreateProject makes a project.
func CreateProject(ctx context.Context, db database.DB, tenant, name, displayName string) (Project, error) {
	if err := errors.Join(input.Name(name), input.Text("displayName", displayName)); err != nil {
		return Project{}, err
	}
	p, err := one[Project](ctx, db, `INSERT INTO projects (tenant, name, display_name) VALUES ($1, $2, $3)
		RETURNING name, display_name, created_at`, tenant, name, displayName)
	return p, inserted(err)
}

// ListProjects returns the projects of a tenant, by name.
func ListProjects(ctx context.Context, db database.DB, tenant string) ([]Project, error) {
	return many[Project](ctx, db, `SELECT name, display_name, created_at FROM projects
		WHERE tenant = $1 ORDER BY name COLLATE "C"`, tenant)
}

// GetProject returns a project.
func GetProject(ctx context.Context, db database.DB, tenant, name string) (Project, error) {
	if !input.ValidName(name) {
		return Project{}, auth.ErrNotFound
	}
	return one[Project](ctx, db, `SELECT name, display_name, created_at FROM projects
		WHERE tenant = $1 AND name = $2`, tenant, name)
}

// UpdateProject changes the display name of a project.
func UpdateProject(ctx context.Context, db database.DB, tenant, name, displayName string) (Project, error) {
	if err := input.Text("displayName", displayName); err != nil {
		return Project{}, err
	}
	if !input.ValidName(name) {
		return Project{}, auth.ErrNotFound
	}
	return one[Project](ctx, db, `UPDATE projects SET display_name = $3 WHERE tenant = $1 AND name = $2
		RETURNING name, display_name, created_at`, tenant, name, displayName)
}

// DeleteProject deletes a project without environments.
func DeleteProject(ctx context.Context, db database.DB, tenant, name string) error {
	if !input.ValidName(name) {
		return auth.ErrNotFound
	}
	return deleted(db.Exec(ctx, "DELETE FROM projects WHERE tenant = $1 AND name = $2", tenant, name))
}

// CreateEnvironment makes an environment in a project.
func CreateEnvironment(ctx context.Context, db database.DB, tenant, project, name string) (Environment, error) {
	if !input.ValidName(project) {
		return Environment{}, auth.ErrNotFound
	}
	if err := input.Name(name); err != nil {
		return Environment{}, err
	}
	e, err := one[Environment](ctx, db, `INSERT INTO environments (tenant, project, name) VALUES ($1, $2, $3)
		RETURNING name, created_at`, tenant, project, name)
	return e, inserted(err)
}

// ListEnvironments returns the environments of a project, by name.
func ListEnvironments(ctx context.Context, db database.DB, tenant, project string) ([]Environment, error) {
	if _, err := GetProject(ctx, db, tenant, project); err != nil {
		return nil, err
	}
	return many[Environment](ctx, db, `SELECT name, created_at FROM environments
		WHERE tenant = $1 AND project = $2 ORDER BY name COLLATE "C"`, tenant, project)
}

// GetEnvironment returns an environment.
func GetEnvironment(ctx context.Context, db database.DB, tenant, project, name string) (Environment, error) {
	if !input.ValidName(project) || !input.ValidName(name) {
		return Environment{}, auth.ErrNotFound
	}
	return one[Environment](ctx, db, `SELECT name, created_at FROM environments
		WHERE tenant = $1 AND project = $2 AND name = $3`, tenant, project, name)
}

// DeleteEnvironment deletes an environment.
func DeleteEnvironment(ctx context.Context, db database.DB, tenant, project, name string) error {
	if !input.ValidName(project) || !input.ValidName(name) {
		return auth.ErrNotFound
	}
	return deleted(db.Exec(ctx, "DELETE FROM environments WHERE tenant = $1 AND project = $2 AND name = $3",
		tenant, project, name))
}
