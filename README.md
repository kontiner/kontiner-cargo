<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/logo/stacked/white/kontiner-cargo-stacked-white.svg">
    <img src="docs/images/logo/stacked/color/kontiner-cargo-stacked-color.svg" alt="Kontiner Cargo logo" width="200">
  </picture>
</p>

# Kontiner Cargo

An API, with MCP, to deploy applications from GitHub on [Kontiner](https://github.com/kontiner/kontiner). It has no web interface: bring your own.

**Status: just started, not usable yet.** It has been tested only against copies of GitHub, Harbor, and a cluster, not the real ones. See the [plan](PLAN.md) and the [tasks](TASKS.md).

## Develop

You need Go (the version in `go.mod`), GNU Make, and Docker. The tests start a PostgreSQL that keeps its data in memory. To use another server, set `KONTINER_CARGO_TEST_DATABASE_URL`.

```sh
make check               # format, vet, tests, build: the same as CI
make contract            # deploys to the real master of Kontiner, without containers
bin/kontiner-cargo       # serves on port 8080
```

To run it in a cluster, see [install](install/README.md).

| Setting | Default | |
|---|---|---|
| `KONTINER_CARGO_SETTINGS` | none | A directory with settings as files, each with the name of the setting. A newline at the end does not count |
| `KONTINER_CARGO_LISTEN` | `:8080` | Address to listen on, with plain HTTP |
| `KONTINER_CARGO_DATABASE_URL` | none, required | PostgreSQL, such as `postgres://user:password@host/name` |
| `KONTINER_CARGO_KONTINER_URL` | none | The API of Kontiner, such as `https://10.0.0.5:6443` |
| `KONTINER_CARGO_KONTINER_CERTS` | none | Directory with `ca.crt`, `tls.crt`, and `tls.key` for it, with the role `platform` (Kontiner v0.1.83 or newer). A renewed certificate is used without a restart |
| `KONTINER_CARGO_APPS_DOMAIN` | none | Every public application gets a [subdomain](#subdomains) of it, such as `apps.example.com` |
| `KONTINER_CARGO_ENCRYPTION_KEY` | none | Keeps the passwords of new databases, encrypted, so that owners can see them again. Make one with `openssl rand -base64 32`, and keep a copy: without it those passwords cannot be shown, but everything goes on |
| `KONTINER_CARGO_LOKI_URL` | none | The Loki of the cluster, for older logs, such as `http://10.0.0.5:30310` after `kt setup monitoring` |
| `KONTINER_CARGO_WEBHOOK_URL` | none | The address of the website that is told about events, such as `https://example.com/webhooks`. Only HTTPS, and not in a private network |
| `KONTINER_CARGO_WEBHOOK_SECRET` | none | Signs the events. Make one with `echo "whsec_$(openssl rand -base64 32)"` |
| `KONTINER_CARGO_GITHUB_…` | none | The [GitHub App](#github-app) |
| `KONTINER_CARGO_URL`, `KONTINER_CARGO_HARBOR_…` | none | The [registry](#registry) |
| `KONTINER_CARGO_ACTIVITY_DAYS` | `90` | Older entries of the [activity log](#activity-log) are deleted, when the program starts and then each day. From 1 to 3650, or `forever` |
| `KONTINER_CARGO_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, or `error` |
| `KONTINER_CARGO_STOP_TIMEOUT` | `20s` | How long running requests may take to finish on a stop |

`/healthz` says that the program runs, and `/readyz` that it takes requests: the database answers, and the program is not stopping. If the database does not answer when the program starts, it waits up to five minutes for it. The program updates its tables when it starts ([rules](internal/database/migrations/README.md)).

### API

**To connect a website, start with [INTEGRATION.md](INTEGRATION.md).**

[`openapi.yaml`](internal/server/openapi.yaml) describes the API. The program serves it at `/openapi.yaml`, without a key. The tests fail when a route is not in it, or when an answer differs from it.

[`postman.json`](postman.json) is a collection for [Postman](https://www.postman.com) with every request. Import it, and set the variables `baseUrl` and `key`, such as to a platform key. Other variables have the names of the tenant, project, and so on, and some requests save an ID for later ones.

- **Put the key only in the current value of the variable:** Postman sends the other one to its servers, and to whoever you share the collection with.
- **Do not run the whole collection at once.** It also deletes what it made.
- Put the digest of a real image in the body of "Deploy an image".

`make postman` writes it again after a change of `openapi.yaml`, and the tests fail until then.

### Keys

```sh
bin/kontiner-cargo platform-key create website    # prints the key once
curl -H "Authorization: Bearer $KEY" localhost:8080/v1/tenants/acme/keys
```

Whoever has a platform key controls every tenant, so only this command makes one, and the API cannot. Keys of a tenant are made through the API, with the role `owner`, `developer`, or `viewer`. [One table](internal/auth/roles.go) says what each role may do.

### Tenants in the cluster

A new tenant is made in Kontiner too. If the cluster already has one with that name, the request is refused, because it may belong to somebody else. Send `"useExisting":true` only if you are sure that it belongs to the same customer. The same goes for a lost answer: a second attempt can find the tenant that the first one made.

Tenants from before this version, or from before Kontiner Cargo got another cluster or the cluster another CA, must be connected first. The log names them at the start. Until then, nothing reaches the cluster for them.

```sh
curl -X PUT -H "Authorization: Bearer $KEY" -d '{"useExisting":true}' localhost:8080/v1/tenants/acme/cluster
```

### Subdomains

A new application is private: nothing can call it but the [callers](#calls-between-applications) that you name. An owner makes it public with `"public":true`, when it is made or with `PATCH`, and private again with `false`. **That is used from the next deployment on.** To use it at once, deploy without an image. Until then, an old address still works. Applications from before this setting keep the address that they had.

With `KONTINER_CARGO_APPS_DOMAIN=apps.example.com`, the public application `web` of the project `shop` is at an address such as `https://shop-web-k3x7p.apps.example.com`, which the API gives as `url`. It ends with five random letters and digits. In any environment but `production`, the name says which: `shop-web-staging-k3x7p`. An application keeps its name, so an older one can lack its environment or the random part. Everyone can open it, so one that is not for everyone needs a login of its own.

**Use a domain only for this**, and not one of your website or its parent. All customers share it, and an application can set cookies for the whole domain. Ask for it to be added to the [Public Suffix List](https://publicsuffix.org) before customers who do not know each other use it: then browsers keep them apart.

Do this in the cluster before you set the domain:

1. Install the entrance with `kt setup traefik`, on ports 80 and 443.
2. Point the DNS name `*.apps.example.com` at its node.
3. Get the wildcard certificate with `scripts/renew-wildcard.sh` of Kontiner, every day ([guide](https://github.com/kontiner/kontiner/blob/main/docs/tenants.md#wildcard-https)).

The deployment of a public application succeeds only when the entrance has its address. If the entrance is missing or down, deployments fail after 10 minutes, and what ran before stays.

**Open one application yourself after that.** Without the certificate, deployments succeed but browsers warn, and Kontiner Cargo does not see it. A new domain, or none, is used by each application from its next deployment on. The old addresses then stop.

An owner can pick another name with `PUT …/applications/web/subdomain` and `{"subdomain":"my-shop"}`. It is used from the next deployment on, and then the old address stops. Names such as `www` and `admin` are reserved, and a tenant can hold at most 100 names when it picks a new one.

A subdomain stays with its application while that is private, and with its tenant when the application is deleted, so that no other customer gets its visitors.

### Stop an application

`PATCH …/applications/web` with `{"stopped":true}`, and then a deployment without an image, stops all its instances. Its address, variables, and deployments stay. A push still builds and deploys, but starts nothing. `false` and another deployment start it again. An operator can use this for a customer who does not pay.

### Domains of customers

An owner can add a domain of their own with `PUT …/applications/web/custom-domain` and `{"domain":"shop.example.org"}`, and remove it with `""`. Each application has at most one, besides its subdomain. It is used from the next deployment on.

The customer puts the domain on Cloudflare, with a proxied `A` record to the address of the entrance and the encryption mode **Full**. Cloudflare shows visitors its certificate, and the entrance has a self-signed one that Kontiner makes and renews. With **Flexible** the browser is redirected forever, and **Full (strict)** refuses that certificate.

**Nothing checks who owns a domain.** The first application that asks has it, so a customer can take the name of somebody else before they do. It gets visitors only if that domain points at the entrance. Customers should remove the DNS record before they remove the domain here.

### Calls between applications

A website can call an API that is not public. The owner names it as a caller, and deploys the API:

```sh
curl -X PATCH -H "Authorization: Bearer $KEY" -d '{"callers":["website"]}' localhost:8080/v1/tenants/acme/projects/shop/environments/production/applications/api
curl -X POST -H "Authorization: Bearer $KEY" -d '{}' localhost:8080/v1/tenants/acme/projects/shop/environments/production/applications/api/deployments
```

The API then has an `internalUrl`, to give to the website in a variable. It is plain HTTP inside the cluster. Only applications of the same environment can be callers. One that is taken off the list is refused after the next deployment of the API, but a connection that is open can stay until it ends.

Every application must answer its health check over HTTP, also one that only works off a queue.

### Quotas

```sh
curl -X PUT -H "Authorization: Bearer $KEY" localhost:8080/v1/tenants/acme/quota \
  -d '{"cpuMillis":4000,"memoryMiB":8192,"storageMiB":51200,"boxes":10,"instances":20}'
```

Only a platform key can do this. **A tenant without a quota has no limits,** so send `quota` when you make a tenant for a customer. `null` is no limit. Everything counts with its limits and all replicas, and so do the volumes of deleted databases. Images have a [quota of their own](#registry).

`GET` on the same address says what is used and left, and `/v1/tenants/acme/volumes` how full each volume is. Owners choose the limits of an application or database within the quota. Kontiner enforces both the quota and those limits.

### Activity log

Every change is stored with the key that made it, in the same transaction. A website can send the name of its user in the header `Kontiner-Cargo-User`. That name is not verified. Read the log at `/v1/tenants/{tenant}/activity`, or at `/v1/activity` with a platform key.

**Entries are deleted after 90 days,** and cannot be brought back. Set `KONTINER_CARGO_ACTIVITY_DAYS` before the first start if you must keep them longer, such as `forever` during a legal dispute. A backup of the database still has them until it expires. Send an ID that says nothing about the person, and not an email address.

### Long work

A request that starts long work returns at once with an operation, to follow at `/v1/tenants/{tenant}/operations/{operation}`. The work goes on after a restart, also in another replica. Send an `Idempotency-Key` to make a request safe to repeat.

### Limits

Each tenant may send 20 requests a second, with a burst of 200. 40 may run at once, with its log streams. Three changes run at once, and others wait up to 10 seconds. One request at a time reads older logs. Above that the answer is `429` with `Retry-After`. Requests of a platform key count for the tenant in their path. The builds of one GitHub account have the same limits. All of this is for each replica.

Requests without a valid key are not limited here, but at the entrance. `install/box.yaml` sets 200 requests a second for each client address, with a burst of 1000, and 500 at once with log streams. Your website has one address for all its customers: raise the numbers before it gets `429` from the entrance. Those have no JSON body. The entrance does not stop a flood from many addresses.

Kontiner Cargo opens up to 20 connections to PostgreSQL. Change that with `pool_max_conns` in the address of the database.

### Webhooks

The website is told when a deploy succeeded or failed, and when the volume of a database is 85% full. Requests are signed as [Standard Webhooks](https://www.standardwebhooks.com) describes, and repeated for 3 days until the website answers `2xx`. The tag Webhooks in `openapi.yaml` has the details. Events from while no address is set are not sent later.

### GitHub App

Register one GitHub App for your installation of Kontiner Cargo. Customers see its name and logo.

- **Callback URL:** a page of your website, which gets the customer back. Turn on "Request user authorization (OAuth) during installation".
- **Webhook URL:** `https://YOUR-CARGO/github/webhook`, with a random secret of at least 20 characters.
- **Events:** Workflow run, and Pull request. GitHub sends those of installations by itself.
- **Permissions:** Metadata to read, Actions to read, which tells how a build goes, and Contents and Workflows to write, which puts the workflow that builds an application into its repository. Pull requests to write is for branches whose rules forbid that: there, a pull request is opened. Without it, such a branch is an error, and all others work. A token to write is made for one repository at a time. Ask for no permission of the organization: then administrators of a repository can install the App too.

| Setting | |
|---|---|
| `KONTINER_CARGO_GITHUB_APP` | The name in its address, `github.com/apps/NAME` |
| `KONTINER_CARGO_GITHUB_CLIENT_ID` | |
| `KONTINER_CARGO_GITHUB_CLIENT_SECRET` | |
| `KONTINER_CARGO_GITHUB_PRIVATE_KEY_FILE` | The `.pem` file that GitHub made |
| `KONTINER_CARGO_GITHUB_WEBHOOK_SECRET` | |

The tag GitHub in `openapi.yaml` says how a website links a customer. This was not tried with the real GitHub yet, only with a copy of what its documentation says.

### Registry

Builds push to a [Harbor](https://goharbor.io), where each tenant gets a project. A build asks GitHub Actions for a token, sends it to `/github/registry-login`, and gets an account that can push only to its tenant's project. It works for an hour at most, and `/github/registry-logout` ends it earlier. An application can use images of this registry only from its own tenant's project, and any image from other registries.

| Setting | |
|---|---|
| `KONTINER_CARGO_URL` | The address of Kontiner Cargo on the internet, such as `https://cargo.example.com`. Tokens of builds are made for it |
| `KONTINER_CARGO_HARBOR_URL` | Such as `https://registry.example.com` |
| `KONTINER_CARGO_HARBOR_USER` | A system robot that may create projects, and in all projects read and delete the project, read its quota, create and delete robots, list, push, pull, and delete repositories, and list and delete artifacts. For quotas per tenant, also list and update quotas in the system |
| `KONTINER_CARGO_HARBOR_PASSWORD` | |

This needs the GitHub App. In Harbor:

- **Set the default storage quota of a project.** Every new tenant gets that one, until a platform key sends `{"limitMiB": 10240}` with `PUT /v1/tenants/{tenant}/quota/images`. `GET /v1/tenants/{tenant}/quota` shows it with what is used. Builds may not push to a project without a quota, and the log says so.
- **Check how long its tokens live**, with "Token Expiration" in the system settings, 30 minutes by default. What a build or worker got from Harbor still works for that long after its account is deleted.

- **Leave "Allow Self-Registration" off,** and make no accounts for customers. The registry is open to the internet, and a build or application gets an account from Kontiner Cargo.
- **Turn on garbage collection**, for example every night. Without it, deleted images still use the disk. Leave "delete untagged artifacts" off: a build that is run again takes the tag from an image that can still be needed.

Old images are deleted every hour. For each application, these stay: the last five that worked, the one in use, those of the last deployment and of the ones that wait, and those of its last five builds. Everything that was pushed in the last 24 hours stays too. This holds for the whole project of a tenant, also for images that a customer pushed under another name. When a tenant is deleted, its project is deleted, unless it was in Harbor before Kontiner Cargo used it. That needs `?deleteImages=true`, and `/v1/deleted-tenants/NAME` says when Harbor has done it.

Each application pulls with an account of its own, which can only pull from its tenant's project. It is a Secret in the Box of the application, and is replaced every 30 days without a restart. It ends by itself after 90 days: if Kontiner Cargo does not run for two months, applications can no longer start on a node that does not have their image. So do not sign in the workers to this registry with `kt worker registry-login`: then every Box on them could pull the images of all tenants.

**Back it up every day**, and try a restore: [install/HARBOR.md](install/HARBOR.md) says how. After a restore, its numbers of accounts must be moved on before Kontiner Cargo uses it again, or that can delete the account of another customer.

Kontiner Cargo itself was not tried with a real Harbor yet, only with a copy that has the rules of the source of Harbor 2.15.0. [TRIAL.md](TRIAL.md) says how to try it, with GitHub and Kontiner.

### Builds from GitHub

`PUT …/applications/{application}/repository` commits the workflow `.github/workflows/kontiner-cargo.PROJECT.ENVIRONMENT.APPLICATION.yml` to a branch. If the rules of the branch forbid that, it opens a pull request, and answers with its address as `pullRequest`. The customer merges it, and only then the builds start. Every push to the branch then builds an image for `linux/amd64` on GitHub's runners, with the `Dockerfile` or with [Railpack](https://railpack.com), and pushes it as `PROJECT/ENVIRONMENT/APPLICATION:COMMIT`. Only the connected branch may push. The steps are in [`action.yml`](action.yml) of this repository. The workflow calls it at the commit of the release that wrote the file, so it does not change by itself: send the same `PUT` again after an update of Kontiner Cargo to use the newer one. If an organization allows only some actions, it must allow `kontiner/kontiner-cargo`. The action then sends the digest to `/github/deploy`, which deploys it unless automatic deploys are off or the branch has a newer commit. So to start an old run again does not bring back its commit: deploy or roll back to that. `GET …/applications/{application}/builds` shows the builds and what became of them.

- The rules of the branch must let the App commit to it.
- The versions of Railpack and `actions/checkout` are fixed in the workflow. After an update of Kontiner Cargo, send the same `PUT` again to get the new ones.
- Only variables that are marked with `build` are there during the build: a Dockerfile gets each one that it names with `ARG`, and Railpack gives them to its commands. Their values can be read in the image or the frontend, so a secret cannot be marked. A changed value needs a new build: push, or run the workflow again on GitHub.
- If a webhook of GitHub does not arrive, GitHub is asked after 10 minutes how the build goes.

The steps were run with a Dockerfile and with Railpack (a small Node.js application), and a registry on one computer. They were not run on GitHub yet.

## License

Kontiner Cargo is licensed under the [Apache License, Version 2.0](LICENSE).
