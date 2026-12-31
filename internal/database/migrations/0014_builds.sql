-- Runs of the workflow that builds an application, as GitHub tells us.
CREATE TABLE builds (
	seq           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	box           text NOT NULL REFERENCES applications (box) ON DELETE CASCADE,
	run           bigint NOT NULL, -- the ID on GitHub
	attempt       integer NOT NULL, -- the same run can be started again
	-- Where to ask for it. The application can have another repository since.
	installation  bigint NOT NULL,
	repository_id bigint NOT NULL,
	repository    text NOT NULL,
	commit        text NOT NULL,
	title         text NOT NULL,
	url           text NOT NULL,
	state         text NOT NULL CHECK (state IN ('queued', 'running', 'succeeded', 'failed', 'cancelled')),
	reason        text NOT NULL DEFAULT '',
	image         text NOT NULL DEFAULT '', -- once it is pushed
	deployment    text NOT NULL DEFAULT '', -- what deployed the image, if something did
	created_at    timestamptz NOT NULL DEFAULT now(),
	finished_at   timestamptz,
	heard_at      timestamptz NOT NULL DEFAULT now(), -- when GitHub last said something, or was asked
	UNIQUE (box, run),
	CHECK ((state IN ('succeeded', 'failed', 'cancelled')) = (finished_at IS NOT NULL))
);

CREATE INDEX builds_unfinished ON builds (heard_at) WHERE finished_at IS NULL;
