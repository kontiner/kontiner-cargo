-- The pull request with the workflow, if the rules of the branch do not let it
-- be committed. Empty once it is merged.
ALTER TABLE sources ADD COLUMN pull_request text NOT NULL DEFAULT '';
-- It was closed without being merged.
ALTER TABLE sources ADD COLUMN pull_request_declined boolean NOT NULL DEFAULT false;
