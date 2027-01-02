-- The variables that the application gets for a database. They all are in one
-- Secret. The first is the connection string.
ALTER TABLE databases ADD COLUMN variables text[] NOT NULL DEFAULT '{}';
UPDATE databases SET variables = ARRAY[variable];
-- The password, encrypted with KONTINER_CARGO_ENCRYPTION_KEY. Null if there was
-- no key when the database was made: then only Kontiner has the password.
ALTER TABLE databases ADD COLUMN sealed_password bytea;
