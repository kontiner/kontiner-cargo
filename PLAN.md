# Dermaga: plan

Dermaga deploys applications from GitHub repositories on [Kontiner](https://github.com/savana-id/kontiner), as Dokploy does on Docker Swarm. Dermaga decides what runs. Kontiner runs it and enforces the limits.

Design agreed on 2026-12-30. Facts about Kontiner were checked in its source at v0.1.64 on the same day. **Nothing is built yet.** Dermaga starts after Kontiner has tenants.

## Decisions

| Topic | Decision | Why |
|---|---|---|
| Shape | A separate project on top of Kontiner | Kontiner stays a general orchestrator |
| Users | Many people, including those who sell hosting | Needs tenants in Kontiner |
| Where it runs | A system Box on `master-worker-node` | As the portal and Traefik do. A name such as `plugin-dermaga` makes it a system Box without a change in Kontiner |
| Access to Kontiner | The new Platform role, not an operator certificate | A break-in must not reach nodes and system Boxes |
| Content of a Box | One application or one template | Small manifests; a rollback or delete touches nothing else |
| Projects and environments | Kept in Dermaga, and set as labels on Boxes | Kontiner does not need to know them |
| Builds | GitHub Actions in the customer's repository; an own builder later | Customer code is built on GitHub's runners, not on our servers |
| Images | A registry reachable from the internet; Harbor for now | Private images on ghcr.io would make each customer create a token by hand |
| Who deploys a new image | Dermaga, through the Go SDK | Kontiner's API stays closed to the internet |
| Billing | None; only a usage report per tenant | Dermaga is free to install, by sellers and companies alike |
| Certificates | Kontiner gets them from Let's Encrypt | Helps users without Dermaga too |

## Model

```
Tenant                      known to Kontiner
└── Project                 Dermaga only
    └── Environment         Dermaga only: production, staging
        └── Box             known to Kontiner: one application or template
```

- Boxes reach each other only through a Service that is shared with `shareWith`, and only within one environment. Dermaga chooses what is shared; Kontiner's firewall enforces it.
- `shareWith` is stored in the revision of the Box that offers the Service. Rolling that Box back can bring back an old list, so Dermaga checks the list again after a rollback.

## Users and sign-in

- One account can belong to several tenants.
- **Roles in a tenant:** an owner manages members and deletes projects, a developer deploys and rolls back, and a viewer sees only status and logs.
- **Installation admin:** a separate role that creates tenants and sets quotas.
- **Sign-in:** GitHub, or email and password. Two-step verification is available for email, because Dermaga is open to the internet.
- **New people** join by invitation. An installation admin can turn on open registration.

## Dermaga and Kontiner Portal

Two separate products. They are not merged, and the portal keeps its name for now.

| | Kontiner Portal | Dermaga |
|---|---|---|
| For | Operators of the cluster | Customers and developers |
| Shows | Nodes, drains, infrastructure alerts, and every Box | Projects, environments, deploys, and logs of their own applications |
| Network | Private network or VPN only | Open to the internet |

**To do, not started:** make this clear in the portal's own description, in its README, its GitHub description, and Kontiner's `docs/portal.md`: the portal is a tool for cluster operators, not for customers.

## Environment variables

- Users enter variables in Dermaga and mark which ones are secret.
- A secret value is stored as a Kontiner Secret, encrypted, and never shown again. It can only be replaced. Other values are stored as a Config, which can be read and edited.
- The application gets both as variables, through `secretEnvFrom` and `configEnvFrom`. Changing one rolls out the application.

## From push to running

1. The customer installs Dermaga's GitHub App and picks a repository.
2. Dermaga writes a workflow file to it. The App needs permission to write workflows.
3. Each push builds the image in GitHub Actions, with the repository's Dockerfile, or with Railpack if it has none.
4. The workflow pushes the image to the registry, tagged with the commit.
5. Dermaga sets the image, by digest, on the Workload.
6. Kontiner starts the new instance, and stops the old one when the new one is ready. Dermaga always sets a readiness check, because without one an application counts as ready once its process runs. An application with a volume has a short pause.
7. If the rollout fails, Kontiner restores the last revision.
8. Dermaga shows the build's status from GitHub and the result of the rollout.

### GitHub App

- One App per Dermaga installation. Each customer installs it on their own account or organization.
- Dermaga records which tenant an installation belongs to, and refuses its use by another tenant.
- GitHub tokens are short-lived and cover only the repositories that the customer picked.
- The signature of every webhook is checked first.

### Preview deployments

- Each pull request gets a temporary Box with its own subdomain, such as `toko-pr-42`. It is deleted when the pull request is closed.
- Previews count toward the tenant's quota, with a limit on how many run at once, for example three.
- The database is new and empty, never a copy of production. Sample data comes from a seed script in the repository.

### Logs and rollback

- **Build logs:** the status and a link to GitHub Actions, where the full log is.
- **Application logs** are shown in Dermaga. Older ones come from Loki, if monitoring is installed.
- **Rollback** with one click to one of the last five deploys, the ones whose images are kept.
- **After a rollback, automatic deploys stop** until the user turns them on again. Otherwise the next push could bring the broken version back.
- A rollback restores the application, not the content of its database. Dermaga says so before the user confirms.

## Technology

The same as Kontiner Portal, so that moving between the two is easy. Components are not shared.

| Part | Choice |
|---|---|
| Backend | Go, with Kontiner's Go SDK |
| Frontend | SvelteKit with TypeScript, Bits UI, and Tailwind CSS |
| Database | PostgreSQL, unlike the portal's SQLite, so that Dermaga can run more than one replica |

As a system Box, every replica runs on `master-worker-node`. More replicas allow updates without downtime, but do not help when that node is down. Traefik runs there too, so customers' applications keep running then but cannot be reached from outside.

## Registry

Harbor for now: one Harbor project per tenant, with its own storage quota, robot accounts, and tag retention. It is the only registry that Dermaga supports for now, also in small installations. It needs at least 2 CPUs, 4 GB of memory, and 40 GB of disk, which is accepted.

Harbor runs as a Box on a worker with a large disk. It cannot have the name of a system Box, because Kontiner always places those on `master-worker-node`. The operator owns it.

Before the registry is opened to the internet:

- **Sign-in without a stored secret.** A GitHub Actions job can ask for an OIDC token that names its repository. It is checked and exchanged for a short permission to push.
- **Tenants are kept apart.** A repository can push only to its own tenant's images, and a Box can use only its own tenant's images from this registry.
- **No anonymous access,** and sign-in attempts are limited.
- **Retention.** The last five images of each application are kept, plus the one in use. They count toward the tenant's disk quota.

Kontiner's own registry is not ready for this: one `push` account can overwrite every image, and one `pull` account can read them all.

## Templates and databases

- **Catalogs.** Templates live in versioned catalog repositories, apart from Dermaga. Anyone can make a catalog, and Dermaga shows which ones are official. Updating a catalog does not change what is already installed.
- **Content.** A template holds Box manifests, the fields of its form, and which Secrets to generate. It names images by digest, and workers pull them from where they are published.
- **One-click database.** Dermaga generates a password, creates a Box with a Workload, a Volume, and a Service, and shares the Service with the application's Box. Secrets belong to one Box, so the connection string is also stored as a Secret of the application's Box and read through `secretEnvFrom`.
- **Shared services.** A template brings its own Redis or database by default. The user can choose one that already runs in the same environment.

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

- Every application gets a subdomain, such as `toko-web.apps.example.com`, under one wildcard certificate.
- For their own domain, customers point DNS at the server and prove ownership with a TXT record. The certificate is made after that.
- A hostname has one owner. Kontiner refuses one that another tenant uses.

## Limits in Dermaga

Kontiner enforces the limits; Dermaga makes them easy to set and see.

- An installation admin sets the quota of each tenant. For each application, Dermaga sets the limit of its Box and the sizes of its volumes.
- The limit of a Box is not in its manifest. Dermaga sets it with the Platform role, and only for a tenant's owner or an installation admin, within the tenant's quota. A developer cannot raise it.
- Every template and one-click database comes with a volume size, which the user can change before installing.
- Dermaga shows what is used and what is left before a deploy, and passes on Kontiner's message when an apply is refused.
- It warns when a volume is 85% full. A full volume refuses writes, and a database can stop on that.

## Usage report

Later, not in the first version. Dermaga shows the CPU, memory, and disk that each tenant uses, for example per month, and lets other tools read the numbers.

- **No billing.** Dermaga is free to install and knows no prices or invoices. A hosting seller can bill from these numbers in their own system; a company can see what each team uses and set quotas by it.
- **Own history.** Dermaga adds up the usage per hour and keeps it itself. Prometheus in Kontiner keeps only 15 days and can have gaps.

## Kontiner changes needed first

### Tenants

1. **Names.** A Box is identified by its tenant and its name, such as `acme/web`. Users write only `web`: the tenant comes from their certificate. Existing Boxes move to the tenant `default`. Volumes, Secrets, logs, and DNS follow the same rule.
2. **Roles,** beside the operator, who still controls the whole cluster:

   | Role | For | May | May not |
   |---|---|---|---|
   | Tenant admin | Customers | Everything in the tenant's Boxes, with delete, `exec`, and Secrets | Nodes, plugins, system Boxes, other tenants |
   | Tenant deployer | Customers' CI | Deploy, roll back, read logs | Delete a Box, `exec`, other tenants |
   | Platform | Dermaga | Create tenants, set quotas, act for any tenant | Nodes and system Boxes |

   Each action of the Platform role is logged with its tenant.
3. **Network.** `shareWith` across tenants is refused. Containers may reach the internet, but not the nodes, private networks, cloud metadata addresses, or port 25. Only an operator can make an exception, per tenant.
4. **Quotas** on CPU, memory, disk, Boxes, and instances.
   - The design is in [Kontiner's plan](https://github.com/savana-id/kontiner/pull/92): a limit per Box on CPU, memory, and storage, and a size for each volume. The limit of a tenant covers all its Boxes together.
   - A manifest that goes over is refused at apply, with what it needs and what is left. The largest number of replicas counts, also with autoscaling.
   - In a Box or tenant with a limit, a workload that sets none gets a default. Without a limit, everything runs as before.
   - The short overlap during a rollout does not count, but is limited.
   - Lowering a quota stops nothing that runs.
   - A volume can only grow. Files outside volumes are limited per instance, 1 GiB by default.
   - Btrfs quotas slow snapshots down. Measure that first.
5. **Nodes are shared by all tenants.** Accepted risk: containers on a node share its kernel, so a kernel flaw can cross the border between tenants. Kontiner's `SECURITY.md` advises against this for tenants who do not trust each other. Review it before selling to strangers.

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
5. **Dermaga:** GitHub App, build, and deploy of one application.
6. **Databases and templates,** then Compose import.
7. **Preview deployments** and customers' own domains.
8. **Usage report** per tenant.

## Open questions

1. **GitHub sign-in to Harbor.** A Harbor hosting company documents OIDC sign-in mapped to robot accounts. It is not confirmed for open source Harbor. Without it, Dermaga checks GitHub's token and creates a short-lived robot account.
2. **Registry on one node.** If that node is down, builds cannot push and other nodes cannot pull new images.
3. **DNS provider.** A wildcard certificate needs access to the provider's API. Which one comes first?
4. **Dermaga's certificate.** How it is stored and renewed.
5. **An own builder,** for example for repositories outside GitHub. Rootless BuildKit cannot run in a normal Kontiner container, because the system calls that it needs are blocked. For now: a special profile on a build node for one's own team, and a VM per build for customers who do not trust each other.
