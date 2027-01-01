-- PostgreSQL databases of customers. Each is a Box, for one application.
CREATE TABLE databases (
	box         text PRIMARY KEY, -- its name in Kontiner, also of its volume
	tenant      text NOT NULL,
	project     text NOT NULL,
	environment text NOT NULL,
	name        text NOT NULL,
	application text NOT NULL REFERENCES applications (box),
	-- The variable of the application with the connection string. It is in this
	-- Secret of the Box of the application, and only there.
	variable    text NOT NULL,
	secret      text NOT NULL,
	secret_size integer NOT NULL,
	-- Whether the application gets the variable: once the database is ready.
	connected   boolean NOT NULL DEFAULT false,
	storage_gib integer NOT NULL,
	memory_mib  integer NOT NULL,
	cpu_millis  integer NOT NULL,
	deleting    boolean NOT NULL DEFAULT false,
	operation   text NOT NULL REFERENCES operations (id), -- the last one
	created_at  timestamptz NOT NULL DEFAULT now(),
	UNIQUE (tenant, project, environment, name),
	FOREIGN KEY (tenant, project, environment) REFERENCES environments (tenant, project, name)
);

CREATE INDEX databases_application ON databases (application);

-- Volumes of deleted databases. Kontiner cannot delete a volume yet, so their
-- data is still there.
CREATE TABLE left_volumes (
	volume      text PRIMARY KEY,
	tenant      text NOT NULL,
	project     text NOT NULL,
	environment text NOT NULL,
	database    text NOT NULL,
	left_at     timestamptz NOT NULL DEFAULT now()
);
