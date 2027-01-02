# Install Kontiner Cargo

Kontiner Cargo runs in the cluster that it uses, as the system Box `plugin-kontiner-cargo` with its own PostgreSQL. Only an operator can read or change that Box. You need `kt` with an operator identity, and the entrance (`kt setup traefik`).

This was tried with the real master of Kontiner in tests and with containers on one computer, not on a real cluster yet.

## With kt setup cargo

Needs Kontiner v0.1.87 or newer, and a release of Kontiner Cargo after v0.1.0.

1. Make a directory with one file for each setting, with its name. The [README](../README.md) lists them. `kt` adds the address and password of the database, the address of Kontiner, and `KONTINER_CARGO_URL`.

   ```sh
   umask 077; mkdir settings
   echo 'apps.example.com' > settings/KONTINER_CARGO_APPS_DOMAIN
   cp ~/Downloads/NAME.private-key.pem settings/github.pem      # of the GitHub App
   # and so on
   ```

2. Install, and do what the command says at the end:

   ```sh
   kt setup cargo --host cargo.example.com --settings settings --image ghcr.io/kontiner/kontiner-cargo
   ```

Kontiner v0.1.84 looks for the image under the earlier name of the organization, and says `NAME_UNKNOWN` or `MANIFEST_UNKNOWN`. So the first install needs `--image`. Updates keep it. The image is public. For a private copy of your own, add `--username` and `--token-file`.

Keep `settings` in a safe place: the cluster does not give it back. To update, run `kt setup cargo`. That also renews the certificate of Kontiner Cargo, so do it at least every 10 months. Kontiner has [the details](https://github.com/kontiner/kontiner/blob/main/docs/cargo.md).

[Backup](#backup) is the same for both ways. After a restore, pass the new volume with `--volume`.

## By hand

For an image of your own, or changes in the Box that `kt setup cargo` would replace. Needs Kontiner v0.1.83 or newer.

### 1. The image

Each [release](https://github.com/kontiner/kontiner-cargo/releases) has an image for amd64 and arm64 on `ghcr.io`, and a `box.yaml` with its digest. Use that file in the steps below.

The image is public. For a private copy of your own, the cluster needs a token, which for GitHub is a classic one with only `read:packages`:

```sh
kt secret set plugin-kontiner-cargo ghcr --from-literal registry=ghcr.io --from-literal username=GITHUB-USER --from-file password=token
```

Then add `imagePullSecrets: [{ref: ghcr}]` to the workload `cargo`, below its `image`. Kontiner has a [guide](https://github.com/kontiner/kontiner/blob/main/docs/private-registry.md) for the token.

To build your own image instead, push it to a registry that the workers can read, and write it with its digest in `install/box.yaml`:

```sh
docker build -f install/Containerfile --build-arg COMMIT=$(git rev-parse HEAD) -t registry.example.com/kontiner-cargo:1 .
docker push registry.example.com/kontiner-cargo:1      # prints the digest
```

`COMMIT` must be on GitHub in `kontiner/kontiner-cargo`: the builds of customers use `action.yml` from there. Without it, they use the one on `main`, which can change.

Do not use the Harbor that Kontiner Cargo manages: if it is down, Kontiner Cargo could not start.

### 2. Its certificate

On the master. The certificate is valid for a year.

```sh
sudo kt master user create cargo-1 --role platform --data-dir /var/lib/kontiner-master --out /root/cargo-1
```

Copy the directory to the computer with `kt`, and delete it on the master. Whoever has it controls every tenant, but not the nodes and system Boxes.

```sh
kt secret set plugin-kontiner-cargo kontiner \
  --from-file ca.crt=cargo-1/ca.crt --from-file tls.crt=cargo-1/client.crt --from-file tls.key=cargo-1/client.key
```

### 3. The settings

One file for each setting, with its name. The [README](../README.md) lists them.

```sh
umask 077; mkdir settings
openssl rand -hex 24 | tr -d '\n' > password
echo "postgres://app:$(cat password)@postgres/app?sslmode=disable" > settings/KONTINER_CARGO_DATABASE_URL
echo 'https://ADDRESS-OF-THE-MASTER:9433'                          > settings/KONTINER_CARGO_KONTINER_URL
echo 'https://cargo.example.com'                                   > settings/KONTINER_CARGO_URL
echo 'apps.example.com'                                            > settings/KONTINER_CARGO_APPS_DOMAIN
# and so on. For the GitHub App:
cp ~/Downloads/NAME.private-key.pem settings/github.pem
echo /run/secrets/settings/github.pem > settings/KONTINER_CARGO_GITHUB_PRIVATE_KEY_FILE

kt secret set plugin-kontiner-cargo database --from-file password=password
( set --; for f in settings/*; do set -- "$@" --from-file "$(basename "$f")=$f"; done
  kt secret set plugin-kontiner-cargo settings "$@" )
```

- `KONTINER_CARGO_URL` needs the settings of Harbor. Leave it out without them.
- Instances must be able to reach the address of the master. `127.0.0.1` does not work.
- Keep `settings` and `password` in a safe place. `kt secret set` replaces the whole Secret, so send all files again when you change one. That starts Kontiner Cargo again without a gap.
- The password is used once, when the database is made. A new one in the Secret does not change it.

### 4. The Box

In `box.yaml`, change the host. Then:

```sh
kt apply -f box.yaml --wait
```

Point the DNS name of the host at the entrance. Its certificate is the Secret `cargo-tls`, and is self-signed until you replace it, which GitHub and browsers refuse:

```sh
kt secret set plugin-kontiner-cargo cargo-tls --from-file tls.crt=fullchain.pem --from-file tls.key=privkey.pem
```

Do that after each renewal too. Get it with Certbot, for example. Do not use `platform-wildcard`: that one is for the domain of the applications, and `cargo.example.com` should not be in it.

Only the entrance reaches the plain HTTP port of Kontiner Cargo, and only its own Box reaches the database. Tenants can call its public address like anybody else.

### 5. The first key

```sh
kt get instances -b plugin-kontiner-cargo
kt exec INSTANCE-OF-cargo -- /kontiner-cargo platform-key create website      # prints the key once
curl -H "Authorization: Bearer $KEY" https://cargo.example.com/v1/tenants
```

## Backup

The database is the volume `kontiner-cargo-data`. [`kt backup`](https://github.com/kontiner/kontiner/blob/main/docs/backup.md) on the node that runs it copies it every day. **Set that up before customers use it,** and see that the volume is in `sudo kt backup list`. The Secrets are in the backup of the master.

Harbor needs [a backup of its own](HARBOR.md).

To restore, on the node that will run it:

```sh
sudo kt backup restore kontiner-cargo-data --as kontiner-cargo-data-2 --identity kontiner-backup.key
```

Write the new name in both places in `box.yaml`, and apply it. What customers did after the backup is then unknown to Kontiner Cargo: applications go on running, but newer ones cannot be seen or deleted with it, and keys that were revoked since then work again. Look at `kt get boxes`, and revoke those keys again.

## Renew its certificate by hand

Once a year, before it ends. Make a new one next to the old one. `kt master user rotate` would revoke the old one at once.

1. Do step 2 again with another name, such as `cargo-2`. The new Secret starts Kontiner Cargo again.
2. Wait until that is done, with `kt get box plugin-kontiner-cargo`, and look at a tenant's quota: `curl … https://cargo.example.com/v1/tenants/NAME/quota`. That asks the cluster.
3. Only now revoke the old one, on the master: `sudo kt master user revoke cargo-1 --data-dir /var/lib/kontiner-master`. An open connection keeps the certificate that it began with, so an instance from before step 1 would lose its access.

## Update by hand

Take `box.yaml` from the new release, make your changes again, and apply it. The new version updates the tables when it starts, while the old one still runs. If it does not become ready, Kontiner goes back to the old one.
