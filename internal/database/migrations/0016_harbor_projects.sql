-- The projects in Harbor, one for each tenant that has pushed or pulled.
CREATE TABLE harbor_projects (
	name       text PRIMARY KEY,
	-- Not a reference: the project must be deleted after the tenant. No other
	-- tenant can get this name.
	tenant     text NOT NULL,
	-- Whether we made it. Else it was there before, and is not ours to delete.
	made       boolean NOT NULL DEFAULT false,
	cleaned_at timestamptz NOT NULL DEFAULT now()
);
