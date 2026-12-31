-- Why the image of a build was not deployed by itself.
ALTER TABLE builds ADD not_deployed text NOT NULL DEFAULT '';
