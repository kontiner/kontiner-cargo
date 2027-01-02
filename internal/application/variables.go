package application

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner/sdk"

	"github.com/kontiner/kontiner-cargo/internal/database"
	"github.com/kontiner/kontiner-cargo/internal/input"
	"github.com/kontiner/kontiner-cargo/internal/kontiner"
	"github.com/kontiner/kontiner-cargo/internal/link"
	"github.com/kontiner/kontiner-cargo/internal/store"
)

// Variable is an environment variable of an application.
type Variable struct {
	Name   string `json:"name"`
	Secret bool   `json:"secret"`
	// Build says that the build gets it too, and not only the application.
	Build bool `json:"build"`
	// Value is missing for a secret: nobody can read it again.
	Value     *string   `json:"value,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
	// Database is the name of the database that this connects to. The variable
	// comes and goes with it.
	Database string `json:"database,omitempty"`

	ref     string // the Secret in Kontiner
	size    int
	pending bool // the database is not ready yet
}

// SetVariable is a new value for a variable.
type SetVariable struct {
	Name  string  `json:"name"`
	Value *string `json:"value"`
	// Secret can be left out for a variable that exists, which stays what it is.
	Secret *bool `json:"secret"`
	// Build can be left out too. A new variable is then not for the build.
	Build *bool `json:"build"`
}

const (
	maxVariables = 100
	// Each secret is a Secret of its own, and Kontiner allows 64.
	maxSecrets = 50
	// Kontiner's limit for the variables in a manifest. PORT is one too.
	maxVariableBytes = 60 << 10
)

var variableRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// Variables returns the variables of an application, by name.
func Variables(ctx context.Context, db database.DB, e Environment, name string) ([]Variable, error) {
	a, err := find(ctx, db, e, name, "")
	if err != nil {
		return nil, err
	}
	list, err := variables(ctx, db, a.box)
	return slices.DeleteFunc(list, func(v Variable) bool { return v.pending }), err
}

// variables also returns those of databases that are not ready, which the
// application must not get yet.
func variables(ctx context.Context, db database.DB, box string) ([]Variable, error) {
	rows, err := db.Query(ctx, `SELECT * FROM (
			SELECT name, value, coalesce(secret, ''), size, updated_at, '', false, build FROM variables WHERE box = $1
			UNION ALL
			SELECT v, NULL, secret, CASE WHEN v = variable THEN secret_size ELSE 0 END, created_at, name, NOT connected, false
				FROM databases, unnest(variables) AS v WHERE application = $1 AND NOT deleting
		) ORDER BY name COLLATE "C"`, box)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Variable, error) {
		var v Variable
		err := row.Scan(&v.Name, &v.Value, &v.ref, &v.size, &v.UpdatedAt, &v.Database, &v.pending, &v.Build)
		v.Secret = v.ref != ""
		return v, err
	})
}

// BuildVariable is a variable that a build gets.
type BuildVariable struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// BuildVariables returns the variables for the build of the application with
// this Box, by name.
func BuildVariables(ctx context.Context, db database.DB, box string) ([]BuildVariable, error) {
	rows, err := db.Query(ctx, `SELECT name, value FROM variables WHERE box = $1 AND build AND value IS NOT NULL ORDER BY name COLLATE "C"`, box)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[BuildVariable])
}

// ChangeVariables sets and removes variables. If that changes something for the
// application, it deploys the image of the last deployment with them; before
// the first deployment there is none, and the first will use them. A build gets
// them when it starts: this starts none.
//
// A secret value goes to Kontiner before the end of the transaction, always as
// a new Secret. So nothing that runs changes, a rollout that fails goes back to
// the old value, and if the transaction fails the Secret is just not used.
func ChangeVariables(ctx context.Context, tx pgx.Tx, cluster *link.Cluster, e Environment, name string, set []SetVariable, remove []string) ([]Variable, *Deployment, error) {
	a, err := forChange(ctx, tx, e, name)
	if err != nil {
		return nil, nil, err
	}
	tenant, err := cluster.Tenant(ctx, tx, e.Tenant)
	if err != nil {
		return nil, nil, err
	}
	list, err := variables(ctx, tx, a.box)
	if err != nil {
		return nil, nil, err
	}
	now := map[string]Variable{}
	for _, v := range list {
		now[v.Name] = v
	}
	set, runs, err := checkChange(now, set, remove)
	if err != nil {
		return nil, nil, err
	}
	if len(set)+len(remove) == 0 {
		return slices.DeleteFunc(list, func(v Variable) bool { return v.pending }), nil, nil
	}

	if _, err := tx.Exec(ctx, "DELETE FROM variables WHERE box = $1 AND name = ANY ($2)", a.box, remove); err != nil {
		return nil, nil, err
	}
	for _, v := range set {
		value, secret := v.Value, (*string)(nil)
		if *v.Secret {
			ref := newSecret()
			if _, err := tenant.PutSecret(ctx, a.box, ref, sdk.SecretUpdate{Values: map[string][]byte{v.Name: []byte(*v.Value)}}); err != nil {
				return nil, nil, err
			}
			value, secret = nil, &ref
		}
		if _, err := tx.Exec(ctx, `INSERT INTO variables (box, name, value, secret, size, build) VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (box, name) DO UPDATE SET value = $3, secret = $4, size = $5, build = $6, updated_at = now()`,
			a.box, v.Name, value, secret, len(*v.Value), *v.Build); err != nil {
			return nil, nil, err
		}
	}
	if list, err = Variables(ctx, tx, e, name); err != nil {
		return nil, nil, err
	}
	if !runs {
		return list, nil, nil
	}
	d, err := deployAgain(ctx, tx, a.box)
	return list, d, err
}

// newSecret names a Secret for one value of one variable.
func newSecret() string { return "var-" + strings.ToLower(rand.Text()) }

// checkChange returns what of set is new, with Secret and Build filled in, and
// whether the application that runs gets something else. The errors name
// variables, and never show a value.
func checkChange(now map[string]Variable, set []SetVariable, remove []string) (changed []SetVariable, runs bool, err error) {
	var problems []error
	problem := func(format string, args ...any) {
		problems = append(problems, input.Error(fmt.Sprintf(format, args...)))
	}

	after := map[string]Variable{}
	for name, v := range now {
		after[name] = v
	}
	seen := map[string]bool{}
	once := func(name string) {
		if seen[name] {
			problem("%s is in the request twice", name)
		}
		seen[name] = true
	}
	ofDatabase := func(name string) bool {
		database := now[name].Database
		if database != "" {
			problem("%s belongs to the database %s, and cannot be changed here", name, database)
		}
		return database != ""
	}
	for i, name := range remove {
		if ofDatabase(name) {
			continue
		}
		if _, ok := now[name]; !ok {
			if variableRE.MatchString(name) {
				problem("%s cannot be removed: there is no such variable", name)
			} else {
				problem("remove[%d] is not the name of a variable", i)
			}
			continue
		}
		once(name)
		delete(after, name)
	}
	runs = len(remove) > 0
	for i, v := range set {
		if ofDatabase(v.Name) {
			continue
		}
		old, exists := now[v.Name]
		if v.Secret == nil && exists {
			v.Secret = &old.Secret
		}
		if v.Build == nil {
			v.Build = &old.Build // false for a new one
		}
		switch {
		case !variableRE.MatchString(v.Name):
			// It is not shown: it can be a value in the wrong place.
			problem("the name of set[%d] must have at most 128 letters, digits, and _, and not start with a digit", i)
			continue
		case v.Name == "PORT":
			problem("PORT is the port in the settings of the application, and cannot be set here")
		case v.Value == nil:
			problem("%s has no value", v.Name)
			continue
		case strings.ContainsRune(*v.Value, 0):
			problem("the value of %s has a zero byte", v.Name)
		case v.Secret == nil:
			problem("%s is new: say with secret whether it is one, true or false", v.Name)
			continue
		case *v.Secret && *v.Build:
			problem("%s is a secret, and cannot be for the build, because its value could be read in the image", v.Name)
		case *v.Build && strings.HasPrefix(v.Name, "BUILDKIT_"):
			problem("%s cannot be for the build: names that start with BUILDKIT_ change how BuildKit works", v.Name)
		}
		once(v.Name)
		after[v.Name] = Variable{Secret: *v.Secret, size: len(*v.Value)}
		// Whether a secret is the same as before is not known.
		if !exists || *v.Secret || old.Secret || *old.Value != *v.Value {
			changed, runs = append(changed, v), true
		} else if old.Build != *v.Build {
			changed = append(changed, v)
		}
	}
	size := 0
	secrets := map[string]bool{} // the variables of a database share one
	for name, v := range after {
		size += len(name) + v.size
		if v.Secret {
			secrets[cmp.Or(v.ref, name)] = true
		}
	}
	if len(after) > maxVariables {
		problem("an application can have %d variables, and this makes %d", maxVariables, len(after))
	}
	if len(secrets) > maxSecrets {
		problem("an application can have %d secret variables, and this makes %d", maxSecrets, len(secrets))
	}
	if size > maxVariableBytes {
		problem("the variables of an application can have %d bytes together, and this makes %d", maxVariableBytes, size)
	}
	return changed, runs, errors.Join(problems...)
}

// clean deletes the Secrets of a Box that nothing uses any more, after a
// deployment succeeded: old values, and those of requests that failed.
func (h handler) clean(ctx context.Context, tenantName, deployment string) error {
	tenant, err := h.cluster.Tenant(ctx, h.db, tenantName)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, h.db, func(tx pgx.Tx) error {
		var box string
		var seq int64
		if err := tx.QueryRow(ctx, "SELECT box, seq FROM deployments WHERE id = $1", deployment).Scan(&box, &seq); err != nil {
			return err
		}
		// ChangeVariables locks this too, so there is no Secret now that is
		// about to be used.
		if _, err := tx.Exec(ctx, "SELECT FROM applications WHERE box = $1 FOR NO KEY UPDATE", box); err != nil {
			return err
		}
		used := map[string]bool{}
		now, err := variables(ctx, tx, box)
		if err != nil {
			return err
		}
		for _, v := range now {
			used[v.ref] = true
		}
		// This deployment runs, and later ones wait.
		manifests, err := store.Many[struct{ Manifest string }](ctx, tx, "SELECT manifest FROM deployments WHERE box = $1 AND seq >= $2", box, seq)
		if err != nil {
			return err
		}
		secrets, err := tenant.ListSecrets(ctx, box)
		if err != nil {
			return err
		}
		for _, s := range secrets {
			inUse := used[s.Name]
			for _, m := range manifests {
				inUse = inUse || strings.Contains(m.Manifest, s.Name)
			}
			if !inUse {
				if err := tenant.DeleteSecret(ctx, box, s.Name); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// deleteSecrets deletes all Secrets of a Box. Kontiner keeps them when it
// deletes the Box.
func deleteSecrets(ctx context.Context, tenant kontiner.Tenant, box string) error {
	secrets, err := tenant.ListSecrets(ctx, box)
	if err != nil {
		return err
	}
	for _, s := range secrets {
		if err := tenant.DeleteSecret(ctx, box, s.Name); err != nil {
			return err
		}
	}
	return nil
}
