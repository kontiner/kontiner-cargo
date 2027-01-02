# Kontiner Cargo: plan

Kontiner Cargo is an API, with an MCP server, that deploys applications from GitHub repositories on [Kontiner](https://github.com/kontiner/kontiner). It does what Dokploy does on Docker Swarm, but has no web interface: a website that uses Kontiner Cargo brings its own, under its own brand. Kontiner Cargo decides what runs. Kontiner runs it and enforces the limits.

Design agreed on 2026-12-30. Facts about Kontiner were checked in its source at v0.1.64 on the same day. **Nothing is built yet.** Kontiner Cargo starts after Kontiner has tenants.

## Decisions

| Topic | Decision | Why |
|---|---|---|
| Shape | A separate project on top of Kontiner | Kontiner stays a general orchestrator |
| Interface | A public API and MCP; no web interface | The first user is deployaja.id. It already has a website, sign-in, and customer accounts, and adds deploys from GitHub |
| Users | Websites that sell hosting, and companies with their own internal site | Needs tenants in Kontiner |
| Where it runs | A system Box on `master-worker-node` | As the portal and Traefik do. A name such as `plugin-kontiner-cargo` makes it a system Box without a change in Kontiner |
| Access to Kontiner | The new Platform role, not an operator certificate | A break-in must not reach nodes and system Boxes |
| Content of a Box | One application or one template | Small manifests; a rollback or delete touches nothing else |
| Projects and environments | Kept in Kontiner Cargo, and set as labels on Boxes | Kontiner does not need to know them |
| Builds | GitHub Actions in the customer's repository; an own builder later | Customer code is built on GitHub's runners, not on our servers |
| Images | A registry reachable from the internet; Harbor for now | Private images on ghcr.io would make each customer create a token by hand |
| Who deploys a new image | Kontiner Cargo, through the Go SDK | Kontiner's API stays closed to the internet |
| Billing | None; only a usage report per tenant | Kontiner Cargo is free to install, by sellers and companies alike |
| Certificates | Kontiner gets them from Let's Encrypt | Helps users without Kontiner Cargo too |

## Model

```
Tenant                      known to Kontiner
└── Project                 Kontiner Cargo only
    └── Environment         Kontiner Cargo only: production, staging
        └── Box             known to Kontiner: one application or template
```

- Boxes reach each other only through a Service that is shared with `shareWith`, and only within one environment. Kontiner Cargo chooses what is shared; Kontiner's firewall enforces it.
- `shareWith` is stored in the revision of the Box that offers the Service. Rolling that Box back can bring back an old list, so Kontiner Cargo checks the list again after a rollback.

## API

The API is the product, so it is stable, versioned, and described with OpenAPI. A website, a script, and the MCP server all use the same public API. There is no private one.

- **Versions.** Paths start with `/v1`. A change that breaks clients gets a new version.
- **Long work.** A deploy returns at once with an ID to follow. A retry with the same idempotency key does not deploy twice.
- **Logs** can be streamed.
- **Webhooks** tell the website about events, such as a deploy that succeeded or failed, or a volume that is 85% full. Each one is signed.
- **Errors** have a stable code and a message, so the website can show its own text.

### Who signs in where

The website keeps its own users, sign-in, and invitations. Kontiner Cargo knows only tenants and keys.

| Key | Held by | May |
|---|---|---|
| Platform key | The website's server | Create tenants, set quotas, make tenant keys, act for any tenant |
| Tenant key, owner | A customer, or the website for them | Everything in one tenant |
| Tenant key, developer | The same | Deploy, roll back, change variables, read logs |
| Tenant key, viewer | The same | Read status and logs |

- The platform key stays on the website's server and never reaches a browser. **Whoever has it controls every tenant.**
- Keys are stored hashed, can expire, and can be revoked.
- The website can send the name of its user with a request. The activity log keeps it beside the key, so it stays clear who did what.

### MCP

- An AI client gets the same actions as the API, with a tenant key and that key's role. A platform key is refused.
- An action that destroys something, such as deleting a project, or that changes what runs, such as a rollback, takes two calls. The first says what will happen and returns a code that is valid for a short time. The second carries out that action only. Kontiner Cargo enforces this; it does not rely on the AI client.
- Secret values are never returned, nor the passwords of databases.
- Logs and repository content can hold text that tries to steer an AI. They are returned as data, marked as untrusted.

## Kontiner Cargo and Kontiner Portal

Two separate products. They are not merged, and the portal keeps its name for now.

| | Kontiner Portal | Kontiner Cargo |
|---|---|---|
| For | Operators of the cluster | Websites and tools that deploy for customers |
| Form | A web interface | An API and MCP, without a web interface |
| Covers | Nodes, drains, infrastructure alerts, and every Box | Projects, environments, deploys, and logs of each tenant |
| Network | Private network or VPN only | Open to the internet |

**To do, not started:** make this clear in the portal's own description, in its README, its GitHub description, and Kontiner's `docs/portal.md`: the portal is a tool for cluster operators, not for customers.

## Environment variables

- Each variable is marked as secret or not.
- A secret value is stored as a Kontiner Secret, encrypted, and the API never returns it. It can only be replaced. Other values can be read and edited.
- A variable that is not a secret can be marked for the build, such as the address of an API for a frontend. Its value can then be read in the image, and the API says so.
- Changing one rolls out the application. If that fails, the version before goes on with its old values. For this, each change of a secret value makes a new Secret, read through `secretEnvFrom`, and the other values are in the manifest: a Config or a Secret that is changed in place would keep the new value.

## From push to running

1. The website sends the customer to GitHub to install the GitHub App and pick a repository. GitHub sends them back to the website.
2. Kontiner Cargo writes a workflow file to it. The App needs permission to write workflows.
3. Each push builds the image in GitHub Actions, with the repository's Dockerfile, or with Railpack if it has none.
4. The workflow pushes the image to the registry, tagged with the commit.
5. Kontiner Cargo sets the image, by digest, on the Workload.
6. Kontiner starts the new instance, and stops the old one when the new one is ready. Kontiner Cargo always sets a readiness check, because without one an application counts as ready once its process runs. An application with a volume has a short pause.
7. If the rollout fails, Kontiner restores the last revision.
8. The API gives the build's status from GitHub and the result of the rollout, and a webhook tells the website.

### GitHub App

- One App per Kontiner Cargo installation, registered by whoever runs it, so customers see that name and logo on GitHub. Each customer installs it on their own account or organization.
- The return from GitHub carries a value that Kontiner Cargo made for that tenant and that works once. Without it, someone could make a customer link the wrong account.
- That value does not prove whose installation it is: the ID of the installation comes through the browser, and anybody can change it. So GitHub is asked, as the customer. They must own the account, or administer every repository of the installation, because GitHub also names members who may only read one.
- Kontiner Cargo records which tenant an installation belongs to, and refuses its use by another tenant.
- GitHub tokens are short-lived and cover only the repositories that the customer picked.
- The signature of every webhook is checked first.

### Preview deployments

- Each pull request gets a temporary Box with its own subdomain, such as `toko-pr-42`. It is deleted when the pull request is closed.
- Previews count toward the tenant's quota, with a limit on how many run at once, for example three.
- The database is new and empty, never a copy of production. Sample data comes from a seed script in the repository.

### Logs and rollback

- **Build logs:** the status and a link to GitHub Actions, where the full log is.
- **Application logs** come through the API. Older ones come from Loki, if monitoring is installed.
- **Rollback** with one call to one of the last five images that worked, the ones that are kept, with the variables and settings of today.
- **After a rollback, automatic deploys stop** until they are turned on again. Otherwise the next push could bring the broken version back.
- A rollback restores the application, not the content of its database. The API's answer says so, for the website to show before the user confirms.

## Technology

| Part | Choice |
|---|---|
| Backend | Go, with Kontiner's Go SDK |
| API | HTTP and JSON, described with OpenAPI |
| MCP | Part of the same program, over HTTP |
| Database | PostgreSQL, so that Kontiner Cargo can run more than one replica |

If a web interface is ever added, it uses the public API like any other client, and Svelte like Kontiner Portal.

As a system Box, every replica runs on `master-worker-node`. More replicas allow updates without downtime, but do not help when that node is down. Traefik runs there too, so customers' applications keep running then but cannot be reached from outside.

## Registry

Harbor for now: one Harbor project per tenant, with its own storage quota, robot accounts, and tag retention. It is the only registry that Kontiner Cargo supports for now, also in small installations. It needs at least 2 CPUs, 4 GB of memory, and 40 GB of disk, which is accepted.

Harbor runs as a Box on a worker with a large disk. It cannot have the name of a system Box, because Kontiner always places those on `master-worker-node`. The operator owns it.

Before the registry is opened to the internet:

- **Sign-in without a stored secret.** A GitHub Actions job can ask for an OIDC token that names its repository. It is checked and exchanged for a short permission to push.
- **Tenants are kept apart.** A repository can push only to its own tenant's images, and a Box can use only its own tenant's images from this registry.
- **No anonymous access,** and sign-in attempts are limited.
- **Retention.** The last five images of each application are kept, plus the one in use. They count toward the tenant's disk quota.

Kontiner's own registry is not ready for this: one `push` account can overwrite every image, and one `pull` account can read them all.

## Templates and databases

- **First version.** PostgreSQL, MariaDB, Redis, and MongoDB are part of Kontiner Cargo, in `internal/application/templates.go`. The catalogs below come later. There is no MySQL: its image has nothing that can answer the HTTP readiness check, and MariaDB works with the same clients.
- **Catalogs.** Templates live in versioned catalog repositories, apart from Kontiner Cargo. Anyone can make a catalog, and the API says which ones are official. Updating a catalog does not change what is already installed.
- **Content.** A template holds Box manifests, the fields to ask the user for, and which Secrets to generate. It names images by digest, and workers pull them from where they are published.
- **Database in one call.** Kontiner Cargo generates a password, creates a Box with a Workload, a Volume, and a Service, and shares the Service with the application's Box. Secrets belong to one Box, so the connection string is also stored as a Secret of the application's Box and read through `secretEnvFrom`. The application gets it once the database is ready, and is then deployed again.
- **Shared services.** A template brings its own Redis or database by default. The caller can choose one that already runs in the same environment.

### Docker Compose import

Only a way in, for people who come from Dokploy or Coolify. One file becomes one Box.

| Compose | Kontiner |
|---|---|
| `services` | Workloads |
| Named volumes | Volumes |
| `ports` | Services, and an Ingress for HTTP |
| `environment`, `env_file` | `env`, Configs, or Secrets |
| `privileged`, `network_mode: host`, host bind mounts, `docker.sock` | Refused, with a clear message |

Containers in Kontiner have no Linux capabilities, and applications listen on port 1024 or above. The importer checks for images that start as root or use port 80 before it applies anything.

## Domains and HTTPS

- Every application that asks for it gets a subdomain, such as `toko-web.apps.example.com`, under one wildcard certificate.
- For their own domain, customers point DNS at the server and prove ownership with a TXT record. The certificate is made after that.
- A hostname has one owner. Kontiner refuses one that another tenant uses.

## Limits in Kontiner Cargo

Kontiner enforces the limits; Kontiner Cargo sets and reports them.

- The platform key sets the quota of each tenant. For each application, Kontiner Cargo sets the limit of its Box and the sizes of its volumes.
- The limit of a Box is not in its manifest. Kontiner Cargo sets it with the Platform role, and only for an owner key, within the tenant's quota, or for the platform key. A developer key cannot raise it.
- Every template and database comes with a volume size, which the caller can change before installing.
- The API gives what is used and what is left, and passes on Kontiner's message when an apply is refused.
- A webhook warns when a volume is 85% full. A full volume refuses writes, and a database can stop on that.

## Usage report

Later, not in the first version. The API gives the CPU, memory, and disk that each tenant uses, for example per month.

- **No billing.** Kontiner Cargo is free to install and knows no prices or invoices. A hosting seller can bill from these numbers in their own system; a company can see what each team uses and set quotas by it.
- **Own history.** Kontiner Cargo adds up the usage per hour and keeps it itself. Prometheus in Kontiner keeps only 15 days and can have gaps.

## Kontiner changes needed first

### Tenants

1. **Names.** A Box is identified by its tenant and its name, such as `acme/web`. Users write only `web`: the tenant comes from their certificate. Existing Boxes move to the tenant `default`. Volumes, Secrets, logs, and DNS follow the same rule.
2. **Roles,** beside the operator, who still controls the whole cluster:

   | Role | For | May | May not |
   |---|---|---|---|
   | Tenant admin | Customers | Everything in the tenant's Boxes, with delete, `exec`, and Secrets | Nodes, plugins, system Boxes, other tenants |
   | Tenant deployer | Customers' CI | Deploy, roll back, read logs | Delete a Box, `exec`, other tenants |
   | Platform | Kontiner Cargo | Create tenants, set quotas, act for any tenant | Nodes and system Boxes |

   Each action of the Platform role is logged with its tenant.
3. **Network.** `shareWith` across tenants is refused. Containers may reach the internet, but not the nodes, private networks, cloud metadata addresses, or port 25. Only an operator can make an exception, per tenant.
4. **Quotas** on CPU, memory, disk, Boxes, and instances.
   - The design is in [Kontiner's plan](https://github.com/kontiner/kontiner/pull/92): a limit per Box on CPU, memory, and storage, and a size for each volume. The limit of a tenant covers all its Boxes together.
   - A manifest that goes over is refused at apply, with what it needs and what is left. The largest number of replicas counts, also with autoscaling.
   - In a Box or tenant with a limit, a workload that sets none gets a default. Without a limit, everything runs as before.
   - The short overlap during a rollout does not count, but is limited.
   - Lowering a quota stops nothing that runs.
   - A volume can only grow. Files outside volumes are limited per instance, 1 GiB by default.
   - Btrfs quotas slow snapshots down. Measure that first.
5. **Nodes are shared by all tenants.** Accepted risk: containers on a node share its kernel, so a kernel flaw can cross the border between tenants. Kontiner's `SECURITY.md` advises against this for tenants who do not trust each other. The project owner confirmed on 2027-01-01 that deployaja.id starts this way, also for customers who do not know each other.

### Other changes

| Need | Today | To add |
|---|---|---|
| Labels on a Box | Metadata holds only a name | Labels for project and environment |
| One-time Job | Only CronJobs, on a schedule | A Job without a schedule, for example for database migrations |
| Hostname owner | Conflicts are checked only within one Box | One owner in the whole cluster |
| Automatic HTTPS | Self-signed or your own certificate | Certificates from Let's Encrypt, renewed by the master |

## Build order

1. **Updates without failed requests in Kontiner.** Today a deploy behind Traefik can give errors for about 5 seconds with one replica, by reading the code.
2. **Limits per Box in Kontiner,** with volume sizes. They help without tenants too.
3. **Tenants in Kontiner:** names and migration, then roles, network limits, and quotas per tenant.
4. **Other Kontiner changes:** hostname owner first, then labels, Jobs, and HTTPS.
5. **Kontiner Cargo, first version:** tenants and keys, projects and environments, the GitHub App, build and deploy, variables, logs, rollback, a subdomain with HTTPS, a PostgreSQL database in one call, webhooks, and the OpenAPI description.
6. **MCP,** on top of the finished API.
7. **Templates,** then Compose import.
8. **Preview deployments** and customers' own domains.
9. **Usage report** per tenant.

The first version is done when a website can connect a repository and show the running application with its database, without anyone using `kt`.

## Open questions

1. **GitHub sign-in to Harbor.** A Harbor hosting company documents OIDC sign-in mapped to robot accounts. It is not confirmed for open source Harbor. Without it, Kontiner Cargo checks GitHub's token and creates a short-lived robot account.
2. **Registry on one node.** If that node is down, builds cannot push and other nodes cannot pull new images.
3. **DNS provider.** A wildcard certificate needs access to the provider's API. Which one comes first?
4. **Kontiner Cargo's certificate.** How it is stored and renewed.
5. **An own builder,** for example for repositories outside GitHub. Rootless BuildKit cannot run in a normal Kontiner container, because the system calls that it needs are blocked. For now: a special profile on a build node for one's own team, and a VM per build for customers who do not trust each other.
6. **One node carries the entrance.** Kontiner Cargo and Traefik run on `master-worker-node`. If it is down, no application can be reached from outside. Kontiner's plan now has a design with several Traefiks and one address that moves between them. Kontiner Cargo itself still runs on one node. Decide whether deployaja.id needs this before it sells deploys.
