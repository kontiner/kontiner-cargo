-- Work that takes longer than a request.
CREATE TABLE operations (
	id          text PRIMARY KEY,
	seq         bigint GENERATED ALWAYS AS IDENTITY UNIQUE,
	tenant      text NOT NULL REFERENCES tenants (name),
	kind        text NOT NULL, -- such as application.deploy
	-- Operations with the same target run one after the other, by seq.
	target      text NOT NULL,
	input       jsonb NOT NULL,
	progress    jsonb,         -- what the next step needs to know
	state       text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued', 'running', 'succeeded', 'failed')),
	reason      text NOT NULL DEFAULT '',
	created_at  timestamptz NOT NULL DEFAULT now(),
	started_at  timestamptz,
	finished_at timestamptz,
	-- For the workers: when the next step is due, how often in a row it could
	-- not be done, and which worker does it now.
	due_at      timestamptz NOT NULL DEFAULT now(),
	failures    integer NOT NULL DEFAULT 0,
	lease       text,
	leased_until timestamptz,
	CHECK ((state IN ('succeeded', 'failed')) = (finished_at IS NOT NULL))
);

CREATE INDEX operations_tenant ON operations (tenant, seq);
CREATE INDEX operations_active ON operations (tenant, target, seq) WHERE finished_at IS NULL;

-- Answers to requests with an Idempotency-Key, to give them again.
CREATE TABLE idempotency_keys (
	api_key    text NOT NULL,
	key        text NOT NULL,
	request    bytea NOT NULL, -- SHA-256 of what was asked for
	status     integer,
	body       text,           -- none: there was none, or it held a secret
	secret     boolean NOT NULL DEFAULT false,
	target     text,
	created_at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (api_key, key)
);

CREATE INDEX idempotency_keys_age ON idempotency_keys (created_at);
