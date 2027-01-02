-- What a database is: one of the templates. All were PostgreSQL before.
ALTER TABLE databases ADD COLUMN template text NOT NULL DEFAULT 'postgres';
-- Whether it runs no instance. Its volume stays.
ALTER TABLE databases ADD COLUMN stopped boolean NOT NULL DEFAULT false;
