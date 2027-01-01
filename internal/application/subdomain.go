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

// SetDomain sets the domain that every public application gets a subdomain of, or
// none if it is empty. A deployment uses the one of when it was started.
func SetDomain(ctx context.Context, db *pgxpool.Pool, domain string) error {
	if domain == "" {
		_, err := db.Exec(ctx, "DELETE FROM apps_domain")
		return err
	}
	_, err := db.Exec(ctx, "INSERT INTO apps_domain (domain) VALUES ($1) ON CONFLICT (single) DO UPDATE SET domain = $1", domain)
	return err
}

const (
	maxLabel = 63 // of a part of a hostname

	// production is the environment whose applications have the short names.
	production = "production"
)

// subdomain is one label, because a wildcard certificate covers only one. It
// says the environment, unless that is production. Two hyphens become one,
// since a name that begins with xn-- stands for other letters, and could look
// like the name of somebody else.
//
// With a suffix, the project and application are cut to what fits. Without
// one, the result can be longer than maxLabel.
func subdomain(e Environment, name, suffix string) string {
	s, end := hyphens(e.Project+"-"+name), ""
	if e.Name != production {
		end = "-" + hyphens(e.Name)
	}
	if suffix != "" {
		end += "-" + suffix
		s = strings.TrimRight(s[:min(len(s), maxLabel-len(end))], "-")
	}
	return s + end
}

func hyphens(s string) string {
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	return s
}

// giveSubdomain gives an application, when it first becomes public, its name below the domain, also if no
// domain is set yet. If it is taken, was once by another tenant, or is too
// long, it gets a random part. db must be a transaction.
func giveSubdomain(ctx context.Context, db database.DB, e Environment, a Application) (Application, error) {
	random := func() string { return strings.ToLower(rand.Text()[:6]) }
	suffix := ""
	if len(subdomain(e, a.Name, "")) > maxLabel {
		suffix = random()
	}
	for {
		name := subdomain(e, a.Name, suffix)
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
		suffix = random()
	}
}

func (a *Application) setURL() {
	if host := a.host(); host != "" {
		a.URL = "https://" + host
	}
}

// host is where the application is on the internet, or "". One that is no
// longer public keeps its subdomain, for when it is public again.
func (a Application) host() string {
	if !a.Public || a.subdomain == "" || a.domain == "" {
		return ""
	}
	return a.subdomain + "." + a.domain
}
