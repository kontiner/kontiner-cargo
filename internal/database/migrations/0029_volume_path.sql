-- Where the volume of an application with images of the customer is. It is empty
-- without a volume, and for one from a template, which decides it.
ALTER TABLE applications ADD COLUMN volume_path text NOT NULL DEFAULT '';
