package application

import (
	"context"
	"crypto/rand"
	"errors"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/savana-id/kontiner-cargo/internal/database"
)

var domainRE = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])$`)

// CheckDomain checks the domain of the applications.
func CheckDomain(s string) error {
	if len(s) > 253-maxLabel-1 || !domainRE.MatchString(s) {
		return errors.New("must be like apps.example.com, in lowercase, without https:// or *")
	}
	return nil
}

// SetDomain sets the domain that every application gets a subdomain of, or
// none if it is empty. A deployment uses the one of when it was started.
func SetDomain(ctx context.Context, db *pgxpool.Pool, domain string) error {
	if domain == "" {
		_, err := db.Exec(ctx, "DELETE FROM apps_domain")
		return err
	}
	_, err := db.Exec(ctx, "INSERT INTO apps_domain (domain) VALUES ($1) ON CONFLICT (single) DO UPDATE SET domain = $1", domain)
	return err
}

const maxLabel = 63 // of a part of a hostname

// subdomain is one label, because a wildcard certificate covers only one. Two
// hyphens become one, since a name that begins with xn-- stands for other
// letters, and could look like the name of somebody else.
func subdomain(project, name, suffix string) string {
	s := project + "-" + name
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	if suffix == "" {
		return s
	}
	most := maxLabel - 1 - len(suffix)
	return strings.TrimRight(s[:min(len(s), most)], "-") + "-" + suffix
}

// giveSubdomain gives an application its name below the domain, also if no
// domain is set yet. If it is taken, or was once by another tenant, it gets a
// random part. db must be a transaction.
func giveSubdomain(ctx context.Context, db database.DB, e Environment, a Application) (Application, error) {
	suffix := ""
	for {
		name := subdomain(e.Project, a.Name, suffix)
		if _, err := db.Exec(ctx, "INSERT INTO subdomains (name, tenant) VALUES ($1, $2) ON CONFLICT DO NOTHING", name, e.Tenant); err != nil {
			return a, err
		}
		owner := ""
		// Locked, so that two applications do not take it at once.
		if err := db.QueryRow(ctx, "SELECT tenant FROM subdomains WHERE name = $1 FOR UPDATE", name).Scan(&owner); err != nil {
			return a, err
		}
		if owner == e.Tenant {
			err := db.QueryRow(ctx, `UPDATE applications SET subdomain = $2 WHERE box = $1 AND NOT EXISTS (SELECT FROM applications WHERE subdomain = $2)
				RETURNING coalesce((SELECT domain FROM apps_domain), '')`, a.box, name).Scan(&a.domain)
			if err == nil {
				a.subdomain = name
				a.setURL()
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return a, err
			}
		}
		suffix = strings.ToLower(rand.Text()[:6])
	}
}

func (a *Application) setURL() {
	if host := a.host(); host != "" {
		a.URL = "https://" + host
	}
}

// host is where the application is on the internet, or "".
func (a Application) host() string {
	if a.subdomain == "" || a.domain == "" {
		return ""
	}
	return a.subdomain + "." + a.domain
}
