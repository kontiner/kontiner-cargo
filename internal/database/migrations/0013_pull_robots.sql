-- Whether an application uses, or used, an image of our own registry. Then its
-- Box has a Secret to pull them.
ALTER TABLE applications ADD private_image boolean NOT NULL DEFAULT false;

-- The accounts in Harbor that can pull for one application.
CREATE TABLE pull_robots (
	robot      bigint PRIMARY KEY,
	-- Not a reference: the robot must be deleted after the application.
	box        text NOT NULL,
	created_at timestamptz NOT NULL DEFAULT now(),
	delete_at  timestamptz -- null for the one in use
);

CREATE INDEX pull_robots_box ON pull_robots (box);
