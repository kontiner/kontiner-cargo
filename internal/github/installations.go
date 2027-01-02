package github

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kontiner/kontiner-cargo/internal/database"
	"github.com/kontiner/kontiner-cargo/internal/input"
	"github.com/kontiner/kontiner-cargo/internal/store"
)

// ErrLinkedElsewhere is the answer to an installation of another tenant.
var ErrLinkedElsewhere = errors.New("the installation belongs to another tenant")

// Link is a way to GitHub and back, for one tenant.
type Link struct {
	State string `json:"state"`
	// InstallURL is for a customer who installs the App, and AuthorizeURL for
	// one who has it installed already.
	InstallURL   string    `json:"installUrl"`
	AuthorizeURL string    `json:"authorizeUrl"`
	ExpiresAt    time.Time `json:"expiresAt"`
}

// Installation is an installation of the App that belongs to a tenant.
type Installation struct {
	ID          int64     `json:"id"`
	Account     string    `json:"account"`
	AccountType string    `json:"accountType"`
	Suspended   bool      `json:"suspended"`
	LinkedAt    time.Time `json:"linkedAt"`
}

const columns = "id, account, account_type, suspended, linked_at"

// Begin makes a link that works for an hour.
func (a *App) Begin(ctx context.Context, tx pgx.Tx, tenant string) (Link, error) {
	if _, err := tx.Exec(ctx, `DELETE FROM github_links WHERE state IN (
		SELECT state FROM github_links WHERE expires_at < now() FOR UPDATE SKIP LOCKED)`); err != nil {
		return Link{}, err
	}
	l := Link{State: rand.Text()}
	l.InstallURL, l.AuthorizeURL = a.InstallURL(l.State), a.AuthorizeURL(l.State)
	err := tx.QueryRow(ctx, "INSERT INTO github_links (state, tenant, expires_at) VALUES ($1, $2, now() + interval '1 hour') RETURNING expires_at",
		l.State, tenant).Scan(&l.ExpiresAt)
	return l, store.Inserted(err)
}

// Finish links an installation to a tenant, with what the customer brought
// back from GitHub. id can be 0 if the customer has one installation. The
// state works once: it is used up if tx is committed.
func (a *App) Finish(ctx context.Context, tx pgx.Tx, tenant, state, code string, id int64) (Installation, error) {
	switch {
	case state == "" || len(state) > 100 || code == "" || len(code) > 500:
		return Installation{}, input.Error("state and code must be as GitHub gave them")
	case id < 0:
		return Installation{}, input.Error("installationId must be as GitHub gave it")
	}
	tag, err := tx.Exec(ctx, "DELETE FROM github_links WHERE state = $1 AND tenant = $2 AND expires_at > now()", state, tenant)
	if err != nil {
		return Installation{}, err
	}
	if tag.RowsAffected() == 0 {
		return Installation{}, input.Error("the state is unknown, expired, or used: begin again")
	}
	r, err := a.proven(ctx, code, id)
	if err != nil {
		return Installation{}, err
	}
	i, err := store.One[Installation](ctx, tx, `INSERT INTO github_installations AS i (id, tenant, account, account_type, suspended, changed_at)
		VALUES ($1, $2, $3, $4, false, $5)
		ON CONFLICT (id) DO UPDATE SET account = excluded.account, suspended = false, changed_at = greatest(i.changed_at, excluded.changed_at)
			WHERE i.tenant = excluded.tenant
		RETURNING `+columns, r.ID, tenant, r.Account.Login, r.Account.Type, r.UpdatedAt)
	if errors.Is(err, store.ErrNotFound) {
		return i, ErrLinkedElsewhere
	}
	return i, store.Inserted(err)
}

// List returns the installations of a tenant, the oldest link first.
func List(ctx context.Context, db database.DB, tenant string) ([]Installation, error) {
	return store.Many[Installation](ctx, db, "SELECT "+columns+" FROM github_installations WHERE tenant = $1 ORDER BY linked_at, id", tenant)
}

// Unlink takes an installation from a tenant. It stays on GitHub. Builds that
// run lose their permission to push.
func Unlink(ctx context.Context, tx pgx.Tx, tenant string, id int64) error {
	if err := store.Deleted(tx.Exec(ctx, "DELETE FROM github_installations WHERE tenant = $1 AND id = $2", tenant, id)); err != nil {
		return err
	}
	return endLogins(ctx, tx, id)
}

// endLogins must come after the change of the installation, which waits for
// logins that begin.
func endLogins(ctx context.Context, tx pgx.Tx, id int64) error {
	_, err := tx.Exec(ctx, "UPDATE registry_logins SET expires_at = now() WHERE installation = $1 AND expires_at > now()", id)
	return err
}

// Receive handles a webhook whose signature was checked. The same one can come
// again, and an old one after a new one. Events that are not needed are
// ignored.
func Receive(ctx context.Context, tx pgx.Tx, event string, body []byte) error {
	if event == "pull_request" {
		return receivePull(ctx, tx, body)
	}
	if event != "installation" {
		return nil
	}
	var in struct {
		Action       string
		Installation remote
	}
	if err := json.Unmarshal(body, &in); err != nil || in.Installation.ID == 0 {
		return input.Error("the body is not an event of an installation")
	}
	i := in.Installation
	if in.Action == "deleted" { // GitHub does not use the ID again
		if _, err := tx.Exec(ctx, "DELETE FROM github_installations WHERE id = $1", i.ID); err != nil {
			return err
		}
		return endLogins(ctx, tx, i.ID)
	}
	tag, err := tx.Exec(ctx, "UPDATE github_installations SET suspended = $2, changed_at = $3 WHERE id = $1 AND changed_at <= $3",
		i.ID, i.SuspendedAt != nil, i.UpdatedAt)
	if err == nil && tag.RowsAffected() > 0 && i.SuspendedAt != nil {
		err = endLogins(ctx, tx, i.ID)
	}
	return err
}
