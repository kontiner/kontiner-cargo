CREATE TABLE applications (
	tenant      text NOT NULL,
	project     text NOT NULL,
	environment text NOT NULL,
	name        text NOT NULL,
	-- The name of its Box in Kontiner. Names there are unique in the whole
	-- cluster, so it has a random part.
	box         text NOT NULL UNIQUE,
	port        integer NOT NULL,
	health_path text NOT NULL,
	replicas    integer NOT NULL,
	cpu_millis  integer NOT NULL,
	memory_mib  integer NOT NULL,
	storage_mib integer NOT NULL,
	deleting    boolean NOT NULL DEFAULT false,
	created_at  timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (tenant, project, environment, name),
	FOREIGN KEY (tenant, project, environment) REFERENCES environments (tenant, project, name)
);

CREATE TABLE deployments (
	id         text PRIMARY KEY,
	seq        bigint GENERATED ALWAYS AS IDENTITY UNIQUE,
	box        text NOT NULL REFERENCES applications (box),
	image      text NOT NULL,
	-- What Kontiner gets. It is made once, so that a step that is done twice
	-- sends the same.
	manifest   text NOT NULL,
	-- Has the state of the deployment.
	operation  text NOT NULL REFERENCES operations (id),
	created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX deployments_box ON deployments (box, seq);
