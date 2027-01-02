package application

import (
	"context"
	"crypto/rand"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kontiner/kontiner-cargo/internal/database"
	"github.com/kontiner/kontiner-cargo/internal/input"
	"github.com/kontiner/kontiner-cargo/internal/store"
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
		err := takeSubdomain(ctx, db, e.Tenant, &a, subdomain(e, a.Name, suffix))
		if !errors.Is(err, store.ErrExists) {
			return a, err
		}
		suffix = random()
	}
}

// takeSubdomain gives an application this name, or returns ErrExists if another
// one has it, or another tenant ever had it. db must be a transaction.
func takeSubdomain(ctx context.Context, db database.DB, tenant string, a *Application, name string) error {
	if _, err := db.Exec(ctx, "INSERT INTO subdomains (name, tenant) VALUES ($1, $2) ON CONFLICT DO NOTHING", name, tenant); err != nil {
		return err
	}
	owner := ""
	// Locked, so that two applications do not take it at once.
	if err := db.QueryRow(ctx, "SELECT tenant FROM subdomains WHERE name = $1 FOR UPDATE", name).Scan(&owner); err != nil {
		return err
	}
	if owner != tenant {
		return store.ErrExists
	}
	err := db.QueryRow(ctx, `UPDATE applications SET subdomain = $2 WHERE box = $1 AND NOT EXISTS (SELECT FROM applications WHERE subdomain = $2)
		RETURNING coalesce((SELECT domain FROM apps_domain), '')`, a.box, name).Scan(&a.domain)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.ErrExists
	}
	if err == nil {
		a.subdomain = name
		a.setURL()
	}
	return err
}

// maxSubdomains is how many names a tenant can hold when it picks a new one. It
// keeps the old ones, so without a limit it could take all the good ones.
const maxSubdomains = 100

// Two hyphens in a row are refused for the reason that subdomain gives.
var subdomainRE = regexp.MustCompile(`^[a-z0-9](-?[a-z0-9])+$`)

// reserved names look like they are the operator's, or can be.
var reserved = strings.Fields(`account accounts admin api app apps assets auth billing cdn cloud console dashboard
	demo deploy dev docs email ftp git help imap login mail media mx news ns1 ns2 panel pay payment payments pop portal
	production registry root secure security signin smtp sso staging static status support test vpn webmail www`)

func checkSubdomain(name string) error {
	if len(name) < 3 || len(name) > maxLabel || !subdomainRE.MatchString(name) {
		return input.Error("subdomain must have 3 to 63 lowercase letters, digits, and single hyphens, and begin and end with a letter or digit")
	}
	if slices.Contains(reserved, name) {
		return input.Error("this subdomain is reserved: pick another one")
	}
	return nil
}

// ChangeSubdomain gives an application a name that the customer picked, from
// the next deployment on. The old one stays with the tenant.
func ChangeSubdomain(ctx context.Context, tx pgx.Tx, e Environment, name, to string) (Application, error) {
	a, err := forChange(ctx, tx, e, name)
	if err != nil {
		return a, err
	}
	if a.subdomain != to {
		if err := checkSubdomain(to); err != nil {
			return a, err
		}
		full := false
		if err := tx.QueryRow(ctx, "SELECT count(*) >= $3 AND NOT coalesce(bool_or(name = $2), false) FROM subdomains WHERE tenant = $1",
			e.Tenant, to, maxSubdomains).Scan(&full); err != nil {
			return a, err
		}
		if full {
			return a, input.Error("this tenant has used too many subdomains: pick one that it had before")
		}
		if err := takeSubdomain(ctx, tx, e.Tenant, &a, to); err != nil {
			return a, err
		}
	}
	return a, a.addCurrent(ctx, tx)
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
