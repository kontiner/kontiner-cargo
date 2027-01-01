-- What was changed, and by whom. Rows are only added. The name and role of the
-- key are copied, and nothing refers to another table, so that a row stays
-- true when a tenant is deleted.
CREATE TABLE activity (
	id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	at         timestamptz NOT NULL DEFAULT now(),
	tenant     text,          -- none: it is about the installation
	action     text NOT NULL, -- such as key.create
	target     text NOT NULL, -- such as the ID of the key
	key_id     text,          -- none: the command line
	key_role   text,
	key_name   text,
	user_name  text,          -- as the holder of the key gave it, not verified
	request_id text
);

CREATE INDEX activity_tenant ON activity (tenant, id);
