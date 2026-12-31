-- Environment variables of applications.
CREATE TABLE variables (
	box        text NOT NULL REFERENCES applications (box) ON DELETE CASCADE,
	name       text NOT NULL,
	value      text,
	-- For a secret: the Secret in Kontiner that has the value. It is only there.
	secret     text,
	size       integer NOT NULL, -- of the value, in bytes
	updated_at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (box, name),
	CHECK ((value IS NULL) <> (secret IS NULL))
);
