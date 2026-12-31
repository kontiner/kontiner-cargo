# Kontiner Cargo: tasks

The [plan](PLAN.md) has the design and the reasons. This file has the work, in the order in which we do it: work from the top.

- **Status:** `[ ]` to do, `[~]` in progress, `[x]` done.
- **Needs** names the tickets that must be done first. `K-…` tickets are changes in [Kontiner](https://github.com/savana-id/kontiner) itself.
- Each ticket has its own branch, named after it, such as `feat/cargo-1-server`. It merges into `work/local`. `work/local` merges into `main` when development is done.
- A question or something to confirm is a nested ticket marked **[CHATGPT]**, such as CARGO-16.1. The answer is written under it, and then it is checked off. A ticket is not done while a question under it is open.
- Numbers never change. A new ticket gets the next free number, wherever it stands in the list.

## Order

The plan puts tenants in Kontiner first, and Kontiner has none yet (checked at v0.1.79 on 2026-12-31). Stage 1 does not need them, so it can start now. **Nothing may be offered to customers before stage 2 is done:** until then nothing in Kontiner keeps tenants apart.

## Stage 1: what does not need tenants in Kontiner

### Base

- [x] **CARGO-1 Server.** A Go program with settings from the environment, health checks, a clean stop, and errors with a stable code and a message. CI runs format, vet, tests, and build. *Needs: nothing.*
  - [x] **CARGO-1.1 [CHATGPT]** Confirm: the program speaks plain HTTP inside the cluster, and Traefik handles HTTPS in front of it.
    - Yes for the isolated test cluster. Terminate HTTPS at Traefik and restrict the HTTP listener to Traefik and health probes.
- [x] **CARGO-2 Database.** PostgreSQL with migrations that are safe when two replicas start at once. Tests run on a real PostgreSQL. *Needs: CARGO-1.*
- [x] **CARGO-3 Keys and roles.** A platform key, and tenant keys for owner, developer, and viewer. Stored hashed; they can expire and be revoked. One table says which role may do what, with a test for each cell. *Needs: CARGO-2.*
  - [x] **CARGO-3.1 [CHATGPT]** Confirm: an owner key may make and revoke keys of its own tenant, also other owner keys. The plan gives an owner "everything in one tenant", but names making tenant keys only for the platform key.
    - Yes. Owners may list, create and revoke tenant keys, including other owner keys, only within their own tenant. They cannot issue platform keys.
  - [x] **CARGO-3.2 [CHATGPT]** Confirm: a developer key may read variables that are not secret, but not create or delete projects and applications. A viewer key may not read variables at all. The table is in `internal/auth/roles.go`.
    - Yes. Developers may read non-secret variables and change variables, but cannot create or delete projects or applications. Viewers cannot read variables. No role can retrieve secret values.
- [~] **CARGO-4 Activity log.** Built; waits for CARGO-4.2. Who did what, in which tenant: the key, and the user name that the website sends. *Needs: CARGO-3.*
  - [x] **CARGO-4.1 [CHATGPT]** Confirm: only owner and platform keys may read the activity log, because it names people. Developer and viewer keys may not.
    - Yes. Allow platform keys and owners of the requested tenant only. Keep activity log access separate from application log access.
  - [ ] **CARGO-4.2 [CHATGPT]** How long are entries kept? They can hold names or email addresses that the website sends, so Indonesia's personal data law (UU PDP) may apply. Nothing is deleted until this is answered.
    - Recommend a configurable 90-day window for incident investigations, with daily cleanup and opaque user IDs where possible. This is a proposed product default. [UU PDP](https://jdih.komdigi.go.id/produk_hukum/view/id/832/t/crc32/) is not the basis for the 90-day figure.
    - **Open, for the project owner:** confirm applicable retention obligations and holds before enabling deletion or collecting customer data.
- [x] **CARGO-5 OpenAPI.** A description of `/v1`, served by the program. A test fails when it and the routes differ. *Needs: CARGO-3.*
- [x] **CARGO-6 Tenants, projects, and environments.** Create, list, change, and delete them. A key of one tenant never sees another tenant's data, with tests. The name of a deleted tenant is not used again, because the activity log finds entries by it. *Needs: CARGO-3, CARGO-4, CARGO-5.*

### Deploy

- [~] **CARGO-7 Kontiner client.** Built; waits for CARGO-7.2. One small interface over the Go SDK, with a fake for tests. It uses an operator certificate on a test cluster only, until K-3. *Needs: CARGO-1.*
  - [x] **CARGO-7.1 [CHATGPT]** Confirm: stage 1 starts before Kontiner has tenants, with an operator certificate on a test cluster only. The plan says that Kontiner Cargo starts after tenants.
    - Yes. Start stage 1 on a test cluster only. Keep customer access closed through stage 2 and replace the operator certificate before onboarding.
  - [ ] **CARGO-7.2** ([steps](TRIAL.md)) For the project owner: which test cluster may Kontiner Cargo use, and in which directory are `ca.crt`, `tls.crt`, and `tls.key` for it? Until then it runs only against the Kontiner of the tests, which acts as the real v0.1.79 does (`make contract`).
- [x] **CARGO-8 Long work.** Operations with an ID to follow, idempotency keys, and work that goes on after a restart of the program. *Needs: CARGO-2.*
- [x] **CARGO-9 Applications.** With limits for each copy; the limit of the Box itself comes with K-11 and CARGO-21. One application becomes one Box: manifest, readiness check, limit of the Box, and rollout by image digest. *Needs: CARGO-6, CARGO-7, CARGO-8.*
  - [x] **CARGO-9.1 [CHATGPT]** Confirm: an application reserves all of its memory, but only a quarter of its CPU limit, so more applications fit on a node and share the CPU when it is busy. See `internal/application/manifest.go`.
    - Yes. Per replica, request the full memory limit and 25% of the CPU limit (minimum 10m). Keep the full CPU limit for bursts and quota accounting.
  - [x] **CARGO-9.2 [CHATGPT]** Does the first version need applications that do not answer HTTP, such as a queue worker? Every deployment gets a readiness check, and Kontiner's is HTTP only, so such an application cannot be deployed now.
    - No. Require an HTTP readiness endpoint for v1 applications. A worker can expose an internal HTTP health endpoint. Defer workers without one until Kontiner supports another readiness check.
- [x] **CARGO-10 Variables.** Each secret value is a new Secret in Kontiner, and the others are in the manifest, so that a failed rollout goes back to the old values. The API never returns a secret value. A change rolls out the application. *Needs: CARGO-9.*
- [x] **CARGO-11 Logs.** Recent logs, also as a stream, and older ones from Loki if it is installed. Older lines of the same millisecond can be in the wrong order until K-12. *Needs: CARGO-9.*
- [x] **CARGO-12 Rollback.** To one of the last five images that worked, beside the one in use. Automatic deploys stop after it, for CARGO-18 to respect. A rollback makes a new manifest, so it does not bring back an old `shareWith`. The answer says that the database is not restored. *Needs: CARGO-9.*
  - [x] **CARGO-12.1 [CHATGPT]** Which variables does a rollback use? Proposed: the old image with the variables and settings of today, so that a password that was replaced does not come back. The other way, with the variables of that deployment, would need the old secret values of the last five deployments; now they are deleted as soon as a newer deployment succeeds.
    - Roll back only the image digest. Use current variables, secrets and settings, and recheck shareWith. If readiness fails, report the failure and keep the current deployment. Never restore old credentials.
- [x] **CARGO-13 PostgreSQL in one call.** A Box with a password, a sized volume, and a Service shared with the application, in the same environment only. The connection string becomes a Secret of the application, which gets it once the database is ready. A database has one application for its whole life, so every revision has the same `shareWith`, also after a failed rollout. An application with a database cannot be deleted. *Needs: CARGO-10.*
  - [ ] **CARGO-13.1 [CHATGPT]** What happens to the data of a deleted database? Kontiner v0.1.79 has no way to delete a volume. Now the volume stays in the cluster, the API says so, and the table `left_volumes` remembers it with its tenant. Proposed: once K-13 is done, erase it 7 days after the delete, and let the platform key undo the delete until then. This also concerns CARGO-4.2.
    - Keep tracking and disclosing retained volumes until K-13. Recommend seven days after deletion with platform-only undo for the original tenant. Block reuse and verify ownership and that the volume is unused before purge. Track backup expiry separately.
    - **Open, for the project owner:** approve the retention window and treatment of existing volumes before enabling automatic deletion.
  - [x] **CARGO-13.2 [CHATGPT]** How do databases get security updates of PostgreSQL? The image is fixed by digest in `internal/application/databases_manifest.go`. A newer digest there reaches an existing database only when its settings are changed next. Proposed: the platform key lists databases with an old image and updates them one by one, each with a short pause. Another major version needs a dump and restore, so it is not part of this.
    - Use a platform-only rolling update to an approved digest within the same major version. Verify a recoverable backup first, update one database at a time in a maintenance window, check connectivity and readiness, and stop on failure. Handle major upgrades separately.
  - [x] **CARGO-13.3 [CHATGPT]** Confirm: the first version has no backups in the API. The operator's `kt backup` copies all volumes once a day, and only the operator can restore one. The website must tell customers this.
    - Yes. Keep backup and restore operator-only in v1. Schedule daily backups and test restoring a live PostgreSQL workload into an isolated environment before launch. Publish the actual recovery window, retention and restore request process. A volume copy alone does not establish recoverability.
- [x] **CARGO-14 Webhooks to the website.** Signed, with retries: deploy succeeded or failed, and a volume that is 85% full. An address in a private network is refused. *Needs: CARGO-8.*
  - [x] **CARGO-14.1 [CHATGPT]** Confirm: one installation has one website, whose address and secret the operator sets with `KONTINER_CARGO_WEBHOOK_URL` and `KONTINER_CARGO_WEBHOOK_SECRET`. It gets the events of all tenants. Tenants cannot set an address of their own, and the API cannot change it. A company whose website is only in its private network gets no webhooks, and has to ask the API.
    - Yes for v1. Send all events to the single operator-configured, trusted platform website. Keep both settings outside the API. Private-only sites must poll. The website must enforce tenant isolation before displaying events.
  - [x] **CARGO-14.2 [CHATGPT]** Confirm: an event that the website does not accept for 3 days is deleted, and only the log of the program says so. The website can still read every deployment through the API, but not that a volume is almost full: the API does not show how full a volume is. Proposed: show that in the API with CARGO-21, and keep the 3 days.
    - Keep the 72-hour retry window. On expiry discard the payload and log the event ID, tenant, type and final failure without secrets. Add current volume usage and capacity to CARGO-21 so polling can detect an ongoing warning. Polling cannot recover a past threshold crossing.

### GitHub

- [~] **CARGO-15 GitHub App.** Built; waits for CARGO-15.2. Link an installation to a tenant with a value that works once, after GitHub proved that the customer may decide about it. Check the signature of every webhook. Refuse an installation of another tenant. *Needs: CARGO-6.*
  - [x] **CARGO-15.1 [CHATGPT]** Confirm: an installation belongs to one tenant. GitHub allows one installation of an App per account, so a customer with one GitHub account and two tenants can deploy from it in only one of them, and uses projects instead. Linking needs the owner of the account, or a user who administers every repository of the installation, with at most 1,000 repositories.
    - Yes for v1. Bind each installation to one tenant and use projects within it. Require a tenant owner or platform key plus verified GitHub account ownership or admin access to every installed repository. Reject incomplete checks and installations over 1,000 repositories.
  - [ ] **CARGO-15.2** ([steps](TRIAL.md)) For the project owner: register a GitHub App for tests, as the README says, and try the link once with the real GitHub. Its documentation does not say which values come back when OAuth during installation is on, or how a wrong `code` is answered. The tests use a copy of GitHub made from the documentation.
- [~] **CARGO-16 Registry access.** Built; waits for CARGO-16.4. Check GitHub's OIDC token and that the repository belongs to the tenant, then create a robot account for that tenant's project. Revoke it after the build, or after a time limit. One Harbor project per tenant, with a quota. A repository pushes only to its own tenant's images, and an application uses only its own tenant's images from this registry. *Needs: CARGO-15.*
  - [x] **CARGO-16.1 [CHATGPT]** Does open source Harbor accept GitHub's OIDC token, mapped to a robot account? Name the version and the documentation.
    - Harbor 2.15.0 documents no direct GitHub Actions token mapping to robots. [OIDC](https://goharbor.io/docs/2.15.0/administration/configure-authentication/oidc-auth/) authenticates users. [Project robots](https://goharbor.io/docs/2.15.0/working-with-projects/project-configuration/create-robot-accounts/) use a secret. Have Cargo verify the token and repository binding, issue credentials for that tenant’s project, and revoke them after the build or on timeout.
  - [x] **CARGO-16.2 [CHATGPT]** Is a registry on one node acceptable? If that node is down, builds cannot push and other nodes cannot pull new images.
    - One node is fine for tests. For deployaja.id, require pushes and pulls to survive losing a node before launch.
  - [x] **CARGO-16.3 [CHATGPT]** Confirm four choices. (a) Workers pull with one robot of the operator that can read all projects, and Kontiner Cargo refuses images of other tenants before a deploy. The other way is a robot for each application in `imagePullSecrets`, so that Harbor refuses too, at the cost of secrets that must be replaced. (b) Only the events `push` and `workflow_dispatch` may push images, so no pull requests until CARGO-31. (c) Every tenant gets the default quota of Harbor, until CARGO-21. (d) After a logout, a token that Docker got from Harbor before can still work until it expires, by default 30 minutes.
    - (a) Use a pull-only [Harbor project robot](https://goharbor.io/docs/2.15.0/working-with-projects/project-configuration/create-robot-accounts/) per application via imagePullSecrets and rotate its secret. Keep Cargo’s tenant check too. Restrict the shared robot to isolated tests. (b) Allow only push and workflow_dispatch from authorized repositories and refs. (c) Use a finite operator-configured Harbor default until CARGO-21. Reject unlimited defaults. (d) Treat issued tokens as usable until their configured expiry after logout. Verify the actual lifetime at installation.
  - [ ] **CARGO-16.4** ([steps](TRIAL.md)) For the project owner: a Harbor for tests, on a machine with 4 GB of memory and 40 GB of disk, to try a login, a push, a logout, and a pull with the account of an application. The tests use a copy made from the source of Harbor 2.15.0. Not certain without a real one: whether a robot may make robots with these permissions.
  - [x] **CARGO-16.5** Do what CARGO-16.3 says. Each application has a robot that can only pull, in `imagePullSecrets`, which is replaced every 30 days. Builds may not push to a project without a storage quota: this is checked at each push instead of at the start, so that it also holds after somebody changes Harbor. The README says how to check how long Harbor's tokens live.
- [~] **CARGO-17 Workflow file.** Built; waits for CARGO-17.3. Written to the repository. It builds with the Dockerfile, or with Railpack without one, and pushes an image tagged with the commit. *Needs: CARGO-15, CARGO-16.*
  - [x] **CARGO-17.1 [CHATGPT]** Is an own builder needed, for repositories outside GitHub? Not planned yet.
    - No for v1. Support GitHub Actions only and revisit when another repository host is required.
  - [x] **CARGO-17.2 [CHATGPT]** Confirm four choices. (a) The workflow is committed straight to the branch. If the rules of the branch forbid it, the API answers with an error, and does not open a pull request. (b) The versions of Railpack and `actions/checkout` are fixed. A customer gets new ones only when the website connects the repository again. (c) Variables of the application are not there during the build, so a frontend that needs an API address while it is built cannot get it. Proposed: a ticket of its own, for variables that are marked for the build. (d) Only `linux/amd64`.
    - Yes for v1. (a) Respect branch rules and return an actionable error without opening a PR. (b) Pin both tools and document reconnection for upgrades. (c) Keep runtime variables out of builds. Track explicitly marked non-secret build variables separately and warn that they may appear in the image or frontend bundle. (d) Support linux/amd64 only.
  - [ ] **CARGO-17.3** ([steps](TRIAL.md)) For the project owner, together with CARGO-15.2 and CARGO-16.4: connect two real repositories, one with a Dockerfile and one without, and push to them. Kontiner Cargo and the registry must be reachable from the internet. Not certain without this: the answer of GitHub for a protected branch, and that `workflow_sha` in the token is the commit of the push: else nothing deploys itself.
- [~] **CARGO-18 From push to running.** Built; is tried with CARGO-17.3. Only the newest commit of the branch deploys itself. A finished build deploys its digest, unless `automaticDeploys` is off. The API gives the status of the build, with a link to its log, and the result of the rollout. *Needs: CARGO-9, CARGO-14, CARGO-17.*
  - [x] **CARGO-18.1 [CHATGPT]** Confirm three choices. (a) The website gets a webhook when a deployment ends, but none when a build fails: it asks the API for the builds. The other way is a new event `build.failed`. (b) An image that was built while automatic deploys were off is not deployed when they are turned on. Somebody deploys it, or pushes again. (c) To start an old run again on GitHub deploys its old commit, like a rollback, but automatic deploys stay on.
    - (a) Yes for v1. Poll builds for failures. (b) Yes. Re-enabling automatic deploys never replays skipped builds. (c) No. Only auto-deploy a build for the current tracked branch head. Recheck before rollout so a stale rerun or late completion cannot replace a newer release. Require an explicit deploy or rollback for an older commit.
- [~] **CARGO-35 Variables for the build.** Built; is tried with CARGO-17.3. A variable that is not a secret can be marked with `build`, such as the address of an API for a frontend. The API warns with `notice` that its value can be read in the image or the frontend, and the website must show that. The workflow asks for the variables when a build starts, so a repository that was connected before this must be connected again. *Needs: CARGO-17.*
  - [x] **CARGO-35.1 [CHATGPT]** Confirm two choices. (a) A variable for the build is there for the running application too. There is no variable for the build only. (b) A new value rolls out the application with its old image, but starts no build. So a frontend keeps the old value until somebody pushes, or runs the workflow again on GitHub. The other way is a call "build again" in the API, for which the GitHub App needs the permission to write Actions.
    - Yes to both for v1. Only non-secret variables can be marked for builds. Keep them available at runtime and warn that changing the runtime value does not rebuild the image. Use a push or rerun the current branch head to update bundled values. No Actions write permission needed.
- [~] **CARGO-19 Image retention.** Built; is tried with CARGO-16.4. The last five images of each application that worked and the one in use stay, as `RollbackTargets` has them, and those of the last deployment, of deployments that wait, and of the last five builds. The rest is deleted after 24 hours. The Harbor project of a deleted tenant is deleted. *Needs: CARGO-12, CARGO-16.*
  - [x] **CARGO-19.1 [CHATGPT]** Confirm two choices. (a) Images that a customer pushed to the project of the tenant under another name are deleted after 24 hours too, if no application uses them. (b) When a tenant is deleted, its images are deleted within a minute, and there is no way back. The data of its databases is another question: CARGO-13.1.
    - (a) Yes for Cargo-managed projects with the 24-hour policy disclosed before upload. Protect active, pending and retained rollback images regardless of name. (b) Revoke access immediately. Start irreversible cleanup only after explicit confirmation that tenant deletion includes all images. Target one minute to start cleanup, retry failures and report pending deletion until Harbor confirms it. Keep database volumes under CARGO-13.1.
  - [x] **CARGO-19.2 Say what goes with a tenant.** From CARGO-19.1 (b): to delete a tenant needs `?deleteImages=true`, and `GET /v1/deleted-tenants/{name}` says `deleting` until Harbor confirms that the images are gone. From (a): the API says, where a repository is connected, that images which a customer pushes under another name are deleted after 24 hours. The website must show both.

## Stage 2: changes in Kontiner

This work is done in the Kontiner repository, with its own tickets there. It is listed here because later tickets wait for it. For K-3 through K-14, checkmarks track local implementation. Kontiner commit `4ecbc40` on `codex/cargo-stage-2` passed tests in 55 Go packages, vet and build. Merge and live cluster verification are still pending. The commit was reviewed on 2026-12-31: all 55 packages pass, and the review added K-15 to K-19. **Do not merge it before K-15, K-16 and K-17.**

- [x] **K-1 Updates without failed requests.** Done in [#94](https://github.com/savana-id/kontiner/pull/94).
- [x] **K-2 Limits per Box and volume sizes.** Done, in v0.1.79.
- [x] **K-3 Tenants: names, then roles.** Includes Platform, tenant admin and tenant deployer roles. *Needs: nothing.*
  - [x] **K-3.1 [CHATGPT]** How are names stored: does the tenant `default` stay as it is (recommended in Kontiner's plan), or does everything move?
    - Keep existing storage keys for default. Qualify other tenants’ keys and test identical names across tenants.
  - [x] **K-3.2 [CHATGPT]** When does the work on tenants start: after Kontiner's long run, as its plan recommends, or now?
    - Implementation started in a separate worktree to preserve the long-run baseline.
- [~] **K-4 Tenants: network.** Built; waits for K-15 and K-16. No `shareWith` across tenants. No access to nodes, private networks, metadata addresses, or port 25. *Needs: K-3.*
- [x] **K-5 Tenants: quotas.** *Needs: K-3.*
- [x] **K-6 One tenant per hostname.** A hostname with its path already belongs to one Box ([#113](https://github.com/savana-id/kontiner/pull/113)). *Needs: K-3.*
- [x] **K-7 Labels on a Box.** For project and environment. Labels are stored with each revision. *Needs: nothing.*
- [x] **K-8 A Job without a schedule.** For example for database migrations. *Needs: nothing.*
- [x] **K-9 Certificates from Let's Encrypt.** With a wildcard certificate. *Needs: nothing.*
  - [x] **K-9.1 [CHATGPT]** Which DNS provider comes first for the wildcard certificate?
    - The operator selects a Certbot DNS-01 plugin. The guide uses Cloudflare as the first example.
    - Before deployment, confirm the actual DNS provider with the project owner.
- [x] **K-12 Order of lines in Loki.** Loki 3.7.0 returns lines with the same time in another order when an answer has more than 12 lines, also with the settings of `kt setup monitoring`. Kontiner records milliseconds, so this mixes up stack traces. Send each line with its own time: add one nanosecond for each further line in the same millisecond. *Needs: nothing.*
- [x] **K-11 Box limits in the Go SDK.** The SDK now has `GetBoxLimits` and `SetBoxLimits`. *Needs: nothing.*
- [x] **K-13 Delete a volume.** In the API and the Go SDK, refused while a Box uses it. Deletion is asynchronous and the name stays reserved. *Needs: nothing.*
- [~] **K-14 Images in the cache of a worker.** Built; waits for K-17. Workers verify registry access with the tenant Box’s own credentials or anonymous access before reusing a cached image. *Needs: nothing.*
- [ ] **K-15 A tenant reaches its worker over IPv6.** The rules for tenants in `internal/podnet/host.go` match IPv4 only. Seen with the real rules in a network namespace: a tenant's instance opened a TCP connection to the worker's link-local address on the bridge, so it reaches every service there that listens on IPv6, such as SSH. Over IPv4 it was blocked. Drop IPv6 that comes in from the bridge in the `input` chain; one such rule closed it in the same test. Add a live test. *Needs: nothing.*
- [ ] **K-16 A tenant reaches the platform's own public addresses.** Only private ranges and the addresses of other workers are blocked. A master, registry or database with a public address can be reached, and the connection comes from the worker's address, so a firewall that trusts the workers lets it in. Block a list of addresses that the operator sets, and always the masters. *Needs: nothing.*
  - [ ] **K-16.1 [CHATGPT]** Must a tenant's application reach the registry or the public API of Kontiner Cargo by its public address? Assumed: only through the public HTTPS entrance on port 443, so all other ports of these addresses are blocked. Image pulls are not affected, since the worker makes them.
- [ ] **K-17 Applications do not start again while the registry is down.** Each start now asks the registry, also for an image that is in the cache, and also in the tenant `default`. Before, a cached image started without it. If the registry fails, an application that crashes or a worker that restarts stays down until it is back. *Needs: nothing.*
  - [ ] **K-17.1 [CHATGPT]** When may a cached image start without asking the registry? Assumed: in `default` always, as before; for another tenant if the registry cannot be reached and this Box has already been allowed that image on this worker. A refusal by the registry always counts.
- [ ] **K-18 A tenant can open a port on every worker.** `type: NodePort`, also with a chosen port, is accepted in a tenant's manifest. This goes around the HTTPS entrance and takes ports from others. Refuse it for tenants. Kontiner Cargo does not use it. *Needs: nothing.*
- [ ] **K-19 Internal names in the answers for a tenant.** Names of volumes come back as `ktn-TENANT--NAME` from a Box, an apply and its result, and an operation shows it in `target` and `ref`. If a client sends such a name back in a manifest, it gets no error: the prefix is added again, which names another, empty volume. Remove the prefix from all answers and refuse names that already have it, with a test. *Needs: nothing.*
- [~] **K-10 Describe the portal as a tool for operators.** Updated Kontiner’s `docs/portal.md`. The portal README and GitHub description remain open. *Needs: nothing.*

## Stage 3: the first version

- [ ] **CARGO-20 Tenants in Kontiner.** Use the Platform role instead of the operator certificate, and create each tenant in Kontiner too. The Platform role cannot list volumes of the whole cluster, so the check for almost full volumes must ask per tenant. *Needs: CARGO-9, K-3, K-4, K-17, K-19.*
- [ ] **CARGO-21 Quotas and limits.** The platform key sets the quota; an owner key sets limits within it; a developer key cannot raise them. The API says what is used and what is left, also how full each volume is. CPU counts with its full limit. *Needs: CARGO-20, K-5, K-11.*
- [ ] **CARGO-22 A subdomain with HTTPS** for every application. *Needs: CARGO-20, K-6, K-9.*
- [ ] **CARGO-23 Install.** An image and a manifest for the system Box `plugin-kontiner-cargo`, with its database, a backup, its own certificate from a Secret, and a guide. The plain HTTP port is open only to Traefik and health checks. The guide says to restart Kontiner Cargo before the old certificate is revoked: a new certificate is used for new connections, but an open one keeps the old certificate. *Needs: CARGO-20.*
  - [x] **CARGO-23.1 [CHATGPT]** How is Kontiner Cargo's own certificate stored and renewed?
    - Mount the Platform client certificate and private key read-only from a dedicated system Box Secret. Have the operator renew before expiry, replace the Secret, reload Cargo and verify access before retiring the old credential.
  - [ ] **CARGO-23.2 [CHATGPT]** Which license? Kontiner uses Apache 2.0. Without one, nobody else may use the code.
    - Recommend Apache-2.0 to match Kontiner. The copyright holder must confirm before publication.
    - **Open, for the project owner:** confirm Apache 2.0.
- [ ] **CARGO-34 Retention of the activity log.** Entries older than a configurable time, 90 days by default, are deleted each day. *Needs: CARGO-4, with the owner's answer to CARGO-4.2.*
- [ ] **CARGO-24 Security review.** Keys, borders between tenants, limits on requests, the registry open to the internet, and whether shared nodes are acceptable for customers of deployaja.id. Before launch, the registry and the entrance must survive the loss of a node, with a test of each. *Needs: CARGO-18, CARGO-21, CARGO-22, CARGO-23, CARGO-34.*
  - [x] **CARGO-24.1 [CHATGPT]** Does deployaja.id need an entrance that survives a lost node? Traefik on several nodes is built in Kontiner; Kontiner Cargo itself still runs on one node.
    - Yes. Use multiple Traefik nodes with failover and test loss of the active node. Cargo’s API still goes down if its single node fails.
  - [ ] **CARGO-24.2 [CHATGPT]** May customers who do not know each other share nodes? Kontiner's `SECURITY.md` advises against it.
    - No. Keep unrelated customers on separate clusters at launch pending an isolation review.
    - **Open, for the project owner:** this differs from the plan, in which tenants share one cluster. One cluster per customer changes what deployaja.id can sell and what it costs, and makes tenants in Kontiner (K-3 to K-6) less urgent for it. Decide before K-3 starts.
- [ ] **CARGO-25 Accept the first version.** On a real cluster, a website connects a repository and shows the running application with its database, without anyone using `kt`. *Needs: every ticket above except K-7, K-8, and K-10.*

## Stage 4: after the first version

- [ ] **CARGO-26 MCP.** The same actions with a tenant key; a platform key is refused. *Needs: CARGO-25.*
- [ ] **CARGO-27 Two calls for risky actions in MCP.** The first says what will happen and returns a code; the second does only that. Logs and repository content are marked as untrusted. *Needs: CARGO-26. Release them together.*
- [ ] **CARGO-28 Templates.** Versioned catalogs, fields to ask for, Secrets to generate, and images by digest. *Needs: CARGO-25.*
- [ ] **CARGO-29 Shared services.** Choose a Redis or database that already runs in the environment. *Needs: CARGO-28.*
- [ ] **CARGO-30 Docker Compose import.** Refuses what is unsafe, and warns about root and port 80 before it applies anything. *Needs: CARGO-28.*
- [ ] **CARGO-31 Preview deployments.** One Box per pull request with a new, empty database and a limit on how many run. Deleted when it closes. *Needs: CARGO-25, K-13; K-8 for a seed script.*
- [ ] **CARGO-32 Customers' own domains.** A TXT record proves ownership before a certificate is made. *Needs: CARGO-25.*
- [ ] **CARGO-33 Usage report.** CPU, memory, and disk per tenant, added up per hour and kept here. *Needs: CARGO-25.*
