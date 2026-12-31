-- Every name that a tenant ever had. The activity log finds entries by the
-- name, so a new tenant must not get the name of a deleted one.
CREATE TABLE tenant_names (
	name text PRIMARY KEY
);
INSERT INTO tenant_names SELECT name FROM tenants;

ALTER TABLE tenants
	ADD COLUMN display_name text NOT NULL DEFAULT '',
	ADD FOREIGN KEY (name) REFERENCES tenant_names (name);

-- Nothing is deleted with what it is in: the references refuse that, also when
-- two requests run at the same time.
CREATE TABLE projects (
	tenant       text NOT NULL REFERENCES tenants (name),
	name         text NOT NULL,
	display_name text NOT NULL DEFAULT '',
	created_at   timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (tenant, name)
);

CREATE TABLE environments (
	tenant     text NOT NULL,
	project    text NOT NULL,
	name       text NOT NULL,
	created_at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (tenant, project, name),
	FOREIGN KEY (tenant, project) REFERENCES projects (tenant, name)
);
