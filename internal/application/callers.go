package application

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/savana-id/kontiner-cargo/internal/database"
	"github.com/savana-id/kontiner-cargo/internal/input"
)

const maxCallers = 50

// setCallers replaces the applications that may call the one with this name and
// Box. They are of the same environment. db must be a transaction.
func setCallers(ctx context.Context, db database.DB, e Environment, name, box string, callers []string) error {
	if len(callers) > maxCallers {
		return input.Error(fmt.Sprintf("callers can have at most %d names", maxCallers))
	}
	seen := map[string]bool{name: true}
	for _, c := range callers {
		if !input.ValidName(c) {
			return input.Error("callers must be names of applications in this environment")
		}
		if seen[c] {
			return input.Error("callers must have each name once, and not the application itself: " + c)
		}
		seen[c] = true
	}
	if _, err := db.Exec(ctx, "DELETE FROM application_callers WHERE application = $1", box); err != nil {
		return err
	}
	// Locked, so that none of them is gone before the end.
	done, err := db.Exec(ctx, "INSERT INTO application_callers (application, caller) SELECT $5, box FROM applications"+where+
		" AND name = ANY ($4) AND NOT deleting FOR KEY SHARE", e.Tenant, e.Project, e.Name, callers, box)
	if err != nil || int(done.RowsAffected()) == len(callers) {
		return err
	}
	rows, err := db.Query(ctx, "SELECT name FROM applications"+where+" AND NOT deleting", e.Tenant, e.Project, e.Name)
	if err != nil {
		return err
	}
	there := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return err
		}
		there[n] = true
	}
	missing := slices.DeleteFunc(slices.Clone(callers), func(c string) bool { return there[c] })
	if rows.Err() != nil {
		return rows.Err()
	}
	return input.Error("callers: this environment has no application " + strings.Join(missing, ", "))
}

// internalURL is where the callers reach the application, or "" without any.
// It is the port of the application and not of the Service: Kontiner connects
// other Boxes to the instances.
func (a Application) internalURL() string {
	if len(a.Callers) == 0 {
		return ""
	}
	return fmt.Sprintf("http://%s.%s.kontiner.internal:%d", web, a.box, a.Port)
}
