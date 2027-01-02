-- Whether an application runs no instances, from its next deployment on.
ALTER TABLE applications ADD COLUMN stopped boolean NOT NULL DEFAULT false;
