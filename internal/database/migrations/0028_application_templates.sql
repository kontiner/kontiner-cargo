-- What an application was installed from, or empty for one with images of the
-- customer, and the size of its volume, or 0 without one.
ALTER TABLE applications ADD COLUMN template text NOT NULL DEFAULT '';
ALTER TABLE applications ADD COLUMN volume_gib integer NOT NULL DEFAULT 0;
-- Whether the volume is of an application. Then the column database has its name.
ALTER TABLE left_volumes ADD COLUMN application boolean NOT NULL DEFAULT false;
