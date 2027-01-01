# Back up and restore Harbor

For a Harbor on one machine, installed as in [TRIAL.md](../TRIAL.md). While that machine is lost, builds fail, and an application starts only on a node that has its image already. What runs goes on.

Tried with Harbor 2.15.0 in containers on one computer, with a few small images and restic 0.18, not with S3 or on a second machine.

## Back up

[`harbor-backup.sh`](harbor-backup.sh) saves the database, the images, the keys, and `harbor.yml` with [restic](https://restic.net), encrypted. Later backups copy only what is new. It keeps 7 daily and 4 weekly ones. Harbor goes on running. Sessions and running jobs are not in it.

1. Make a bucket **at another provider or in another region**, and an access key for only that bucket.
2. On the machine with Harbor, as root:

   ```sh
   apt install restic
   install -m 0755 harbor-backup.sh /usr/local/bin/harbor-backup
   install -m 0600 /dev/null /etc/harbor-backup.env
   ```

   Write in `/etc/harbor-backup.env`:

   ```sh
   HARBOR_DIR=/root/harbor
   RESTIC_REPOSITORY=s3:https://s3.example.com/my-harbor-backup
   RESTIC_PASSWORD=...
   AWS_ACCESS_KEY_ID=...
   AWS_SECRET_ACCESS_KEY=...
   ```

   `HARBOR_DIR` has `harbor.yml`. Make the password with `openssl rand -hex 32`. **Keep a copy of this file away from the machine. Without the password, no backup can be read.**
3. `/etc/systemd/system/harbor-backup.service`:

   ```ini
   [Unit]
   Description=Back up Harbor
   Wants=network-online.target
   After=network-online.target docker.service

   [Service]
   Type=oneshot
   EnvironmentFile=/etc/harbor-backup.env
   Environment=HOME=/root
   ExecStart=/usr/local/bin/harbor-backup
   ```

   `/etc/systemd/system/harbor-backup.timer`. Harbor collects garbage at 00:00 UTC if that is set to daily, so this is later:

   ```ini
   [Unit]
   Description=Back up Harbor every day

   [Timer]
   OnCalendar=*-*-* 03:30:00 UTC
   Persistent=true

   [Install]
   WantedBy=timers.target
   ```

4. Make the first one, and turn on the timer:

   ```sh
   set -a; . /etc/harbor-backup.env; set +a
   restic init
   systemctl daemon-reload && systemctl start harbor-backup && systemctl enable --now harbor-backup.timer
   ```

**Look at it every week**, because nothing tells you when it fails: `restic snapshots` must show one of today, and `restic check` no errors. Try a restore before customers use it, and write down how long it took.

Whoever breaks into the machine can delete the backups too. Turn on versioning or object lock in the bucket if the provider has it.

## Restore

**The old machine must stay off.** All commands as root on a new machine with Docker, Caddy, and restic.

1. Put your copy of `/etc/harbor-backup.env` in place. Unpack the installer of **the same version** of Harbor into the same directory as before, and do not run `install.sh`. Then bring back the files, which go to the same paths as before:

   ```sh
   set -a; . /etc/harbor-backup.env; set +a
   restic restore latest --tag harbor --target /
   ```

2. Start only the database, and fill it:

   ```sh
   cd "$HARBOR_DIR" && data=$(sed -n 's/^data_volume: *//p' harbor.yml)
   ./prepare
   docker compose up -d postgresql
   docker exec harbor-db pg_isready -U postgres -d registry      # again, until it accepts connections
   docker exec -i harbor-db pg_restore -U postgres -d registry --clean --if-exists --exit-on-error < "$data/backup/registry.dump"
   ```

3. **Do not leave this out.** Harbor numbers its accounts, and would give the numbers that it used after the backup to new ones. Kontiner Cargo still has the old numbers, and deletes accounts by number: it could delete the one of another customer. Accounts that were deleted after the backup also work again. This skips the numbers, and ends every account of a project after a day, also one that you made by hand:

   ```sh
   docker exec -i harbor-db psql -U postgres -v ON_ERROR_STOP=1 registry <<'SQL'
   SELECT setval('robot_id_seq', (SELECT last_value FROM robot_id_seq) + 1000000);
   UPDATE robot SET expiresat = extract(epoch FROM now() + interval '1 day') WHERE project_id > 0;
   SQL
   ```

4. Start the rest, and point the DNS name at this machine:

   ```sh
   docker compose up -d
   curl -fsS https://registry.DOMAIN/api/v2.0/ping     # Pong
   ```

5. **On the same day**, let Kontiner Cargo make new accounts for all applications. Otherwise none can start on a node without its image after that day:

   ```sh
   kt get instances -b plugin-kontiner-cargo
   kt exec INSTANCE-OF-postgres -- psql -U postgres app -c "UPDATE pull_robots SET created_at = now() - interval '31 days' WHERE delete_at IS NULL"
   ```

   It makes 20 every half minute. This must become 0:

   ```sh
   kt exec INSTANCE-OF-postgres -- psql -U postgres app -c "SELECT count(*) FROM pull_robots WHERE delete_at IS NULL AND created_at < now() - interval '30 days'"
   ```

6. Turn on the backup as above, without `restic init`.

What happened after the backup is undone in Harbor:

- **Images that were pushed since are gone.** Build those applications again. Until then they start only on nodes that have the image.
- **Quotas that were changed since** have their old value. Send them again.
- **Projects of tenants that were deleted since are back**, and Kontiner Cargo does not know them any more. Delete each project `cargo-NAME` whose tenant is not in `GET /v1/tenants`. Otherwise a new tenant with that name would get its images.
