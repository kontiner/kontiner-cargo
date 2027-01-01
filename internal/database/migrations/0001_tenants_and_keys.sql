CREATE TABLE tenants (
	name       text PRIMARY KEY,
	created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE api_keys (
	id         text PRIMARY KEY,
	-- Only a platform key has no tenant.
	tenant     text REFERENCES tenants (name),
	role       text NOT NULL CHECK (role IN ('platform', 'owner', 'developer', 'viewer')),
	name       text NOT NULL,
	-- SHA-256 of the key. The key itself is not stored anywhere.
	hash       bytea NOT NULL UNIQUE,
	created_at timestamptz NOT NULL DEFAULT now(),
	expires_at timestamptz,
	revoked_at timestamptz,
	CHECK ((role = 'platform') = (tenant IS NULL))
);

CREATE INDEX api_keys_tenant ON api_keys (tenant);
