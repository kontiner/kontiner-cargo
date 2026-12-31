-- Off after a rollback, so that the next push does not bring the version back
-- that was left.
ALTER TABLE applications ADD COLUMN automatic_deploys boolean NOT NULL DEFAULT true;

-- For a rollback, the ID of the deployment whose image it uses again.
ALTER TABLE deployments ADD COLUMN rollback_to text NOT NULL DEFAULT '';
