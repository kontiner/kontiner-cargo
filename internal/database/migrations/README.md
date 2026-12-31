# Migrations

One file for each change, named `0001_what_it_does.sql`, with numbers that follow each other. The program applies the new ones when it starts.

- **Never change a file that is released.** The program refuses to start when an applied file differs. Add a new one instead.
- **The previous version must still work after a migration.** During an update both versions run for a moment. To remove a column, first release a version that does not use it.
- All new files run in one transaction, so do not use `COMMIT` or `CREATE INDEX CONCURRENTLY`.
