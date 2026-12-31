-- The names below the domain of the applications. A name stays with its tenant
-- when the application is deleted. Else another customer could take it, and get
-- the visitors, callbacks, and cookies that were meant for the first.
CREATE TABLE subdomains (
	name   text PRIMARY KEY,
	tenant text NOT NULL REFERENCES tenant_names (name)
);

-- NULL for an application that was made before this. It gets one when it is
-- deployed.
ALTER TABLE applications ADD COLUMN subdomain text UNIQUE REFERENCES subdomains (name);

-- KONTINER_CARGO_APPS_DOMAIN of the program that started last. No row is none.
CREATE TABLE apps_domain (
	single boolean PRIMARY KEY DEFAULT true CHECK (single),
	domain text NOT NULL
);
