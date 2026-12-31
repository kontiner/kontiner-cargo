-- Whether a variable is there during the build too. Then its value can be read
-- in the image, so a secret cannot have this.
ALTER TABLE variables ADD build boolean NOT NULL DEFAULT false,
	ADD CHECK (NOT build OR secret IS NULL);
