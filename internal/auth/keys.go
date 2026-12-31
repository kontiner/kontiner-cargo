package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner-cargo/internal/database"
)

// prefix makes a key easy to recognize, for people and for secret scanners.
const prefix = "kcargo_"

// Errors.
var (
	ErrInvalidKey = errors.New("the key is unknown, expired, or revoked")
	ErrNotFound   = errors.New("not found")
)

// InputError says what is wrong with a value that a caller gave.
type InputError string

func (e InputError) Error() string { return string(e) }

// Key describes an API key, without the key itself.
type Key struct {
	ID        string     `json:"id"`
	Tenant    string     `json:"tenant,omitempty"`
	Role      Role       `json:"role"`
	Name      string     `json:"name"`
	CreatedAt time.Time  `json:"createdAt"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	RevokedAt *time.Time `json:"revokedAt,omitempty"`
}

// Keys stores the API keys.
type Keys struct{ db database.DB }

// NewKeys returns the keys in db.
func NewKeys(db database.DB) *Keys { return &Keys{db} }

const columns = "id, coalesce(tenant, ''), role, name, created_at, expires_at, revoked_at"

func scan(row pgx.CollectableRow) (Key, error) {
	var k Key
	err := row.Scan(&k.ID, &k.Tenant, &k.Role, &k.Name, &k.CreatedAt, &k.ExpiresAt, &k.RevokedAt)
	return k, err
}

// hash needs no salt and no slow function: a key is 130 random bits, so it
// cannot be guessed from its hash as a password can.
func hash(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

// Create makes a key and returns it with its secret, which cannot be read
// again. The tenant is empty for a platform key only.
func (k *Keys) Create(ctx context.Context, tenant string, role Role, name string, expiresAt *time.Time) (Key, string, error) {
	switch {
	case tenant == "" && role != Platform, tenant != "" && !role.TenantRole():
		return Key{}, "", InputError("role must be owner, developer, or viewer")
	case strings.TrimSpace(name) == "" || utf8.RuneCountInString(name) > 100 || strings.ContainsFunc(name, unicode.IsControl):
		return Key{}, "", InputError("name must have 1 to 100 characters, on one line")
	case expiresAt != nil && !expiresAt.After(time.Now()):
		return Key{}, "", InputError("expiresAt must be in the future")
	}
	secret := prefix + rand.Text()
	rows, err := k.db.Query(ctx, `INSERT INTO api_keys (id, tenant, role, name, hash, expires_at)
		VALUES ($1, nullif($2, ''), $3, $4, $5, $6) RETURNING `+columns,
		"key_"+strings.ToLower(rand.Text()), tenant, role, name, hash(secret), expiresAt)
	if err != nil {
		return Key{}, "", err
	}
	key, err := pgx.CollectExactlyOneRow(rows, scan)
	if err != nil {
		return Key{}, "", fmt.Errorf("create key: %w", err)
	}
	return key, secret, nil
}

// Find returns the key with this secret, or ErrInvalidKey.
func (k *Keys) Find(ctx context.Context, secret string) (Key, error) {
	if !strings.HasPrefix(secret, prefix) {
		return Key{}, ErrInvalidKey
	}
	rows, err := k.db.Query(ctx, "SELECT "+columns+` FROM api_keys
		WHERE hash = $1 AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now())`, hash(secret))
	if err != nil {
		return Key{}, err
	}
	key, err := pgx.CollectExactlyOneRow(rows, scan)
	if errors.Is(err, pgx.ErrNoRows) {
		return Key{}, ErrInvalidKey
	}
	return key, err
}

// List returns the keys of a tenant, or the platform keys if tenant is empty.
// It includes the ones that are expired or revoked.
func (k *Keys) List(ctx context.Context, tenant string) ([]Key, error) {
	rows, err := k.db.Query(ctx, "SELECT "+columns+` FROM api_keys
		WHERE coalesce(tenant, '') = $1 ORDER BY created_at, id`, tenant)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scan)
}

var idRE = regexp.MustCompile(`^key_[a-z0-9]+$`)

// Revoke ends a key of a tenant, or a platform key if tenant is empty.
// Revoking it again changes nothing. The key stays in the list, so that the
// activity log can still name it.
func (k *Keys) Revoke(ctx context.Context, tenant, id string) error {
	if !idRE.MatchString(id) {
		return ErrNotFound
	}
	tag, err := k.db.Exec(ctx, `UPDATE api_keys SET revoked_at = coalesce(revoked_at, now())
		WHERE id = $1 AND coalesce(tenant, '') = $2`, id, tenant)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

var tenantRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// TenantExists reports whether there is a tenant with this name.
func (k *Keys) TenantExists(ctx context.Context, name string) (ok bool, err error) {
	if !tenantRE.MatchString(name) {
		return false, nil
	}
	err = k.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM tenants WHERE name = $1)", name).Scan(&ok)
	return ok, err
}
