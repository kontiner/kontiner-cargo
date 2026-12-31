-- Permissions of builds to push. Each is a robot account in Harbor, which is
-- deleted after the build, or when it expires.
CREATE TABLE registry_logins (
	-- The ID of the token of GitHub that was exchanged, so that it works once.
	token        text PRIMARY KEY,
	tenant       text NOT NULL,
	installation bigint NOT NULL,
	repository   bigint NOT NULL,
	run          text NOT NULL,
	robot        bigint, -- in Harbor; none before it is made, and once it is deleted
	username     text NOT NULL DEFAULT '',
	-- When the robot must go. The token has expired by then too.
	expires_at   timestamptz NOT NULL
);

CREATE INDEX registry_logins_expiry ON registry_logins (expires_at);
