-- Links of tenants to GitHub that were begun. The state goes to GitHub and
-- back with the customer, and works once, for this tenant only.
CREATE TABLE github_links (
	state      text PRIMARY KEY,
	tenant     text NOT NULL REFERENCES tenants (name),
	expires_at timestamptz NOT NULL
);

-- Installations of the GitHub App. Each belongs to one tenant.
CREATE TABLE github_installations (
	id           bigint PRIMARY KEY, -- of GitHub
	tenant       text NOT NULL REFERENCES tenants (name),
	account      text NOT NULL,
	account_type text NOT NULL,
	suspended    boolean NOT NULL,
	-- When GitHub last changed it, because webhooks can come in any order.
	changed_at   timestamptz NOT NULL,
	linked_at    timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX github_installations_tenant ON github_installations (tenant);
