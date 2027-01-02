package application

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/kontiner/kontiner-cargo/internal/input"
	"github.com/kontiner/kontiner-cargo/internal/store"
)

// SetCustomDomain gives an application a hostname of the customer, or none if it
// is empty, from the next deployment on. Nothing proves that the customer owns
// it: the first application that asks has it.
func SetCustomDomain(ctx context.Context, tx pgx.Tx, e Environment, name, domain string) (Application, error) {
	a, err := forChange(ctx, tx, e, name)
	if err != nil {
		return a, err
	}
	if domain != "" {
		if len(domain) > 253 || !domainRE.MatchString(domain) {
			return a, input.Error("domain must be like shop.example.com, in lowercase, without https:// or *")
		}
		// Those names are given by giveSubdomain and ChangeSubdomain.
		if a.domain != "" && strings.HasSuffix("."+domain, "."+a.domain) {
			return a, input.Error("this domain is the operator's: change the subdomain instead")
		}
	}
	a, err = one(ctx, tx, "UPDATE applications SET custom_domain = nullif($2, '') WHERE box = $1 RETURNING "+columns, a.box, domain)
	if err != nil {
		return a, store.Inserted(err)
	}
	return a, a.addCurrent(ctx, tx)
}
