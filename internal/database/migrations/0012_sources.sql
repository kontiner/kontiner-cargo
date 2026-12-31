-- The repository on GitHub that an application is built from.
CREATE TABLE sources (
	box           text PRIMARY KEY REFERENCES applications (box) ON DELETE CASCADE,
	tenant        text NOT NULL,
	-- Not a reference: the link can be deleted, and come back.
	installation  bigint NOT NULL,
	repository_id bigint NOT NULL,
	repository    text NOT NULL, -- owner/name, as it was then
	branch        text NOT NULL,
	directory     text NOT NULL,
	workflow      text NOT NULL, -- the path of the file that builds it
	connected_at  timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX sources_repository ON sources (repository_id);

-- What a build may push ends when its branch is disconnected.
ALTER TABLE registry_logins ADD ref text NOT NULL DEFAULT '';
