// Package tenant keeps tenants, their projects, and the environments of those.
package tenant

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/savana-id/kontiner-cargo/internal/database"
	"github.com/savana-id/kontiner-cargo/internal/input"
	"github.com/savana-id/kontiner-cargo/internal/store"
)

// Tenant is a customer.
type Tenant struct {
	Name        string    `json:"name"`
	DisplayName string    `json:"displayName,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
}

// Deleted is a tenant that was deleted.
type Deleted struct {
	Name      string    `json:"name"`
	DeletedAt time.Time `json:"deletedAt"`
	// Images is "deleting" until the registry has confirmed that they are gone,
	// then "deleted". It is "kept" if the project in the registry was there
	// before Kontiner Cargo used it: then the operator must delete it.
	Images string `json:"images"`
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

// Create makes a tenant. db must be a transaction.
func Create(ctx context.Context, db database.DB, name, displayName string) (Tenant, error) {
	if err := errors.Join(input.Name(name), input.Text("displayName", displayName)); err != nil {
		return Tenant{}, err
	}
	if name == "default" {
		return Tenant{}, input.Error("default is the tenant of Kontiner for Boxes that belong to no customer; choose another name")
	}
	if strings.Contains(name, "--") {
		return Tenant{}, input.Error("the name of a tenant cannot have -- in it")
	}
	if _, err := db.Exec(ctx, "INSERT INTO tenant_names (name) VALUES ($1)", name); err != nil {
		return Tenant{}, store.Inserted(err)
	}
	return store.One[Tenant](ctx, db, `INSERT INTO tenants (name, display_name) VALUES ($1, $2)
		RETURNING name, display_name, created_at`, name, displayName)
}

// List returns up to limit tenants by name, those after the given one.
func List(ctx context.Context, db database.DB, after string, limit int) ([]Tenant, error) {
	return store.Many[Tenant](ctx, db, `SELECT name, display_name, created_at FROM tenants
		WHERE name COLLATE "C" > $1 ORDER BY name COLLATE "C" LIMIT $2`, after, limit)
}

// Get returns a tenant.
func Get(ctx context.Context, db database.DB, name string) (Tenant, error) {
	return store.One[Tenant](ctx, db, "SELECT name, display_name, created_at FROM tenants WHERE name = $1", name)
}

// Update changes the display name of a tenant.
func Update(ctx context.Context, db database.DB, name, displayName string) (Tenant, error) {
	if err := input.Text("displayName", displayName); err != nil {
		return Tenant{}, err
	}
	return store.One[Tenant](ctx, db, `UPDATE tenants SET display_name = $2 WHERE name = $1
		RETURNING name, display_name, created_at`, name, displayName)
}

// Delete deletes a tenant without projects and without work that runs, and
// its keys, finished operations, and links to GitHub. The registry deletes its
// images after that. db must be a transaction.
func Delete(ctx context.Context, db database.DB, name string) (Deleted, error) {
	if err := deleteAll(ctx, db, name); err != nil {
		return Deleted{}, err
	}
	if _, err := db.Exec(ctx, "UPDATE tenant_names SET deleted_at = now() WHERE name = $1", name); err != nil {
		return Deleted{}, err
	}
	return GetDeleted(ctx, db, name)
}

// GetDeleted returns a tenant that was deleted.
func GetDeleted(ctx context.Context, db database.DB, name string) (Deleted, error) {
	if !input.ValidName(name) {
		return Deleted{}, store.ErrNotFound
	}
	// The project is in the table until Harbor has deleted it.
	return store.One[Deleted](ctx, db, `SELECT n.name, n.deleted_at,
			CASE WHEN p.name IS NULL THEN 'deleted' WHEN p.made THEN 'deleting' ELSE 'kept' END
		FROM tenant_names n LEFT JOIN harbor_projects p ON p.tenant = n.name WHERE n.name = $1 AND n.deleted_at IS NOT NULL`, name)
}

func deleteAll(ctx context.Context, db database.DB, name string) error {
	if _, err := db.Exec(ctx, "DELETE FROM api_keys WHERE tenant = $1", name); err != nil {
		return err
	}
	// Applications and databases keep theirs, so this fails while there are any.
	err := store.Deleted(db.Exec(ctx, "DELETE FROM operations WHERE tenant = $1 AND finished_at IS NOT NULL", name))
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	for _, table := range []string{"github_links", "github_installations"} {
		if _, err := db.Exec(ctx, "DELETE FROM "+table+" WHERE tenant = $1", name); err != nil {
			return err
		}
	}
	// Builds that run lose their permission to push.
	if _, err := db.Exec(ctx, "UPDATE registry_logins SET expires_at = now() WHERE tenant = $1 AND expires_at > now()", name); err != nil {
		return err
	}
	return store.Deleted(db.Exec(ctx, "DELETE FROM tenants WHERE name = $1", name))
}

// CreateProject makes a project.
func CreateProject(ctx context.Context, db database.DB, tenant, name, displayName string) (Project, error) {
	if err := errors.Join(input.Name(name), input.Text("displayName", displayName)); err != nil {
		return Project{}, err
	}
	p, err := store.One[Project](ctx, db, `INSERT INTO projects (tenant, name, display_name) VALUES ($1, $2, $3)
		RETURNING name, display_name, created_at`, tenant, name, displayName)
	return p, store.Inserted(err)
}

// ListProjects returns the projects of a tenant, by name.
func ListProjects(ctx context.Context, db database.DB, tenant string) ([]Project, error) {
	return store.Many[Project](ctx, db, `SELECT name, display_name, created_at FROM projects
		WHERE tenant = $1 ORDER BY name COLLATE "C"`, tenant)
}

// GetProject returns a project.
func GetProject(ctx context.Context, db database.DB, tenant, name string) (Project, error) {
	if !input.ValidName(name) {
		return Project{}, store.ErrNotFound
	}
	return store.One[Project](ctx, db, `SELECT name, display_name, created_at FROM projects
		WHERE tenant = $1 AND name = $2`, tenant, name)
}

// UpdateProject changes the display name of a project.
func UpdateProject(ctx context.Context, db database.DB, tenant, name, displayName string) (Project, error) {
	if err := input.Text("displayName", displayName); err != nil {
		return Project{}, err
	}
	if !input.ValidName(name) {
		return Project{}, store.ErrNotFound
	}
	return store.One[Project](ctx, db, `UPDATE projects SET display_name = $3 WHERE tenant = $1 AND name = $2
		RETURNING name, display_name, created_at`, tenant, name, displayName)
}

// DeleteProject deletes a project without environments.
func DeleteProject(ctx context.Context, db database.DB, tenant, name string) error {
	if !input.ValidName(name) {
		return store.ErrNotFound
	}
	return store.Deleted(db.Exec(ctx, "DELETE FROM projects WHERE tenant = $1 AND name = $2", tenant, name))
}

// CreateEnvironment makes an environment in a project.
func CreateEnvironment(ctx context.Context, db database.DB, tenant, project, name string) (Environment, error) {
	if !input.ValidName(project) {
		return Environment{}, store.ErrNotFound
	}
	if err := input.Name(name); err != nil {
		return Environment{}, err
	}
	e, err := store.One[Environment](ctx, db, `INSERT INTO environments (tenant, project, name) VALUES ($1, $2, $3)
		RETURNING name, created_at`, tenant, project, name)
	return e, store.Inserted(err)
}

// ListEnvironments returns the environments of a project, by name.
func ListEnvironments(ctx context.Context, db database.DB, tenant, project string) ([]Environment, error) {
	if _, err := GetProject(ctx, db, tenant, project); err != nil {
		return nil, err
	}
	return store.Many[Environment](ctx, db, `SELECT name, created_at FROM environments
		WHERE tenant = $1 AND project = $2 ORDER BY name COLLATE "C"`, tenant, project)
}

// GetEnvironment returns an environment.
func GetEnvironment(ctx context.Context, db database.DB, tenant, project, name string) (Environment, error) {
	if !input.ValidName(project) || !input.ValidName(name) {
		return Environment{}, store.ErrNotFound
	}
	return store.One[Environment](ctx, db, `SELECT name, created_at FROM environments
		WHERE tenant = $1 AND project = $2 AND name = $3`, tenant, project, name)
}

// DeleteEnvironment deletes an environment.
func DeleteEnvironment(ctx context.Context, db database.DB, tenant, project, name string) error {
	if !input.ValidName(project) || !input.ValidName(name) {
		return store.ErrNotFound
	}
	return store.Deleted(db.Exec(ctx, "DELETE FROM environments WHERE tenant = $1 AND project = $2 AND name = $3",
		tenant, project, name))
}
