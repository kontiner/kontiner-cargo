# Connect your website to Kontiner Cargo

For the developer of a website, such as a hosting service, whose customers deploy from GitHub. Kontiner Cargo is the API behind it. Your customers never see it, and never need `kt`, the GitHub Marketplace, or a workflow file.

```mermaid
sequenceDiagram
    participant C as Customer
    participant W as Your website
    participant K as Kontiner Cargo
    participant G as GitHub
    C->>W: Connect GitHub
    W->>K: begin a link
    W-->>C: redirect to GitHub
    C->>G: install the App, pick repositories
    G-->>W: back, with code and state
    W->>K: link the installation
    C->>W: pick a repository
    W->>K: connect the repository
    K->>G: commit the workflow, or open a pull request
    G->>K: build, push, deploy
    K->>W: webhook: deployment.succeeded
```

Every request and answer is described in [`openapi.yaml`](internal/server/openapi.yaml), which Kontiner Cargo also serves at `/openapi.yaml`. Generate a client from it, or try it with [`postman.json`](postman.json).

## What you need first

From whoever runs Kontiner Cargo ([install guide](install/README.md)):

| What | How |
|---|---|
| The address of Kontiner Cargo | Such as `https://cargo.example.com` |
| A platform key for your backend | `kontiner-cargo platform-key create website`, which prints it once |
| The callback URL of the GitHub App | Set it to a page of your website, such as `https://example.com/github/callback`. "Request user authorization (OAuth) during installation" must be on |
| The GitHub App can be installed by others | In the settings of the App. A private one works only for the account that owns it |
| The address for events | `KONTINER_CARGO_WEBHOOK_URL`, such as `https://example.com/webhooks/cargo`, and `KONTINER_CARGO_WEBHOOK_SECRET` |
| A domain for applications | `KONTINER_CARGO_APPS_DOMAIN`. Without it, applications run but have no public address |

## Four rules

1. **The platform key stays on your backend.** It controls every tenant. Never send it to a browser or an app, and never put it in a repository.
2. **Your backend decides who may do what.** Kontiner Cargo sees only your key, not your user. Before each request, check that the user who is logged in belongs to the tenant in the path. Take the tenant from your session or database, never from the browser alone.
3. **Send an `Idempotency-Key` with every change,** a new random value for each. After a timeout, send the same request with the same value: it is not carried out twice.
4. **Escape what customers wrote:** log lines, commit titles, and reasons of failures.

The examples use this:

```sh
CARGO=https://cargo.example.com     # and KEY, the platform key
cargo() {  # METHOD PATH [BODY]
  curl -sS -X "$1" "$CARGO$2" -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' \
    -H "Idempotency-Key: $(openssl rand -hex 16)" -H 'Kontiner-Cargo-User: user-123' ${3:+--data-binary "$3"}
}
```

`Kontiner-Cargo-User` is for the activity log. Send an ID of your user that says nothing about the person, and not an email address.

## 1. A customer signs up: make a tenant

One tenant for each customer or team. Always send a quota: without one, a tenant has no limits.

```sh
cargo POST /v1/tenants '{"name":"toko","displayName":"Toko Siti","quota":{"cpuMillis":4000,"memoryMiB":8192,"storageMiB":51200,"boxes":10,"instances":20}}'
```

Names have up to 30 lowercase letters, digits, and `-`. **They can never change,** and the name of a tenant stays taken after it is deleted. Keep the name in your database next to the customer, and show `displayName`.

`exists_in_cluster` means that the cluster has a tenant with this name, maybe of somebody else. Choose another name.

## 2. The customer connects GitHub

**Begin,** when the customer clicks "Connect GitHub":

```sh
cargo POST /v1/tenants/toko/github/links
# {"state":"…","installUrl":"https://github.com/apps/…","authorizeUrl":"https://github.com/login/…","expiresAt":"…"}
```

Keep `state` in the session of the customer, and redirect to `installUrl`. For a customer who has the App installed already, redirect to `authorizeUrl`.

**They come back** to your callback page, with `code`, `state`, and after an installation also `installation_id`. Then:

1. Compare `state` with the one in the session, and stop if it differs. Else somebody could link their GitHub account to another customer.
2. Send the values on from your backend, soon. The code works once.

```sh
cargo POST /v1/tenants/toko/github/installations '{"state":"STATE","code":"CODE","installationId":12345}'
```

Leave out `installationId` if the address had none. Show the customer something useful for these errors:

| Code | What to do |
|---|---|
| `invalid_request`, the code is wrong, expired, or used | Redirect to `authorizeUrl` again, with the same `state` |
| `several_installations` | The message lists them. Let the customer choose, redirect to `authorizeUrl`, and send the choice as `installationId` |
| `linked_elsewhere` | This GitHub account belongs to another tenant. Unlink it there first |

Later, `GET /v1/tenants/toko/github/installations` lists what is linked.

## 3. Make the application

```sh
cargo POST /v1/tenants/toko/projects '{"name":"shop"}'
cargo POST /v1/tenants/toko/projects/shop/environments '{"name":"production"}'
E=/v1/tenants/toko/projects/shop/environments/production
cargo POST $E/applications '{"name":"web","public":true,"healthPath":"/","memoryMiB":512}'
```

A project holds environments, and an environment holds applications. A simple website can make one project for each application, with the environment `production`, and not show either.

What the program of the customer must do:

- **Listen on the port in the variable `PORT`,** which is 8080 unless you set `port`.
- **Answer `healthPath` with 2xx or 3xx,** or the deployment fails.
- **Run without root,** and keep nothing in files: they are lost when it stops.

An application is private unless you send `"public":true`. Then its address is `url` in `GET $E/applications/web`.

## 4. Variables and a database

Do this before step 5, so that the first deployment has them.

```sh
cargo PATCH $E/applications/web/variables '{"set":[{"name":"API_TOKEN","value":"…","secret":true},{"name":"PUBLIC_API","value":"https://api.example.com","build":true}]}'
cargo POST $E/databases '{"name":"db","application":"web"}'
```

- `secret`: nobody can read the value again, so show an empty field.
- `build`: also there while the image is built, for frontends. Everyone can read it in the result, so show the `notice` of the answer.
- The database is PostgreSQL 17. The application gets its connection string in `DATABASE_URL`. Making it takes a while: ask for `GET $E/databases/db` until `state` is `succeeded` or `failed`.

## 5. Connect a repository

List what the customer may pick, then connect one:

```sh
cargo GET '/v1/tenants/toko/github/installations/12345/repositories?limit=100'
cargo PUT $E/applications/web/repository '{"installationId":12345,"repository":"siti/shop","branch":"main","directory":"."}'
```

Kontiner Cargo commits a workflow to the branch, and the first build starts. It uses the `Dockerfile` in `directory`, or Railpack if there is none. After that, every push to the branch is built and deployed.

**Look for `pullRequest` in the answer.** It is there when the rules of the branch forbid the commit. Show it as a button, "Merge this on GitHub to start": nothing is built before that. It disappears once the customer merged it. With `pullRequestDeclined`, the customer closed it, and connecting again opens another.

Tell customers that the registry is only for these images: others are deleted after 24 hours.

## 6. Show the progress

```sh
cargo GET $E/applications/web/builds        # queued, running, succeeded, failed, cancelled
cargo GET $E/applications/web/deployments   # queued, running, succeeded, failed
cargo GET $E/applications/web/status        # how many instances are ready
```

**Builds:** ask every few seconds while the page is open. There is no event for them, also not for one that fails. `url` is the log on GitHub, `deployment` what the build started, and `notDeployed` why it started nothing.

**Deployments:** an event tells you when one ends. If it fails, the version before goes on, so say "Your last version is still running" and show `reason`.

### Events

Kontiner Cargo sends a `POST` to your webhook address:

```json
{"type":"deployment.succeeded","timestamp":"2027-01-02T03:04:05Z",
 "data":{"tenant":"toko","project":"shop","environment":"production","application":"web","deployment":"dep_…","image":"…"}}
```

The types are `deployment.succeeded`, `deployment.failed`, and `volume.almost_full`, when a database is 85% full. They are signed as [Standard Webhooks](https://www.standardwebhooks.com) describes, which has libraries for most languages. In Node.js:

```js
import express from 'express'
import { Webhook } from 'standardwebhooks'

const webhook = new Webhook(process.env.CARGO_WEBHOOK_SECRET) // whsec_…

// The signature is over the raw body, so do not parse it before.
app.post('/webhooks/cargo', express.raw({ type: 'application/json' }), async (req, res) => {
  let event
  try {
    event = webhook.verify(req.body.toString(), req.headers) // also checks the time
  } catch {
    return res.sendStatus(401)
  }
  await saveOnce(req.headers['webhook-id'], event) // yours: do nothing if the ID is known
  res.sendStatus(204)
})
```

- Answer `2xx` within 15 seconds, and do slow work after that. Else it is sent again, for 3 days.
- An event can come twice, with the same `webhook-id`, or after a later one: compare `timestamp`.
- Answer `2xx` to types that you do not know. New ones can come.

### Logs

`GET $E/applications/web/logs` has the recent lines. `…/logs/stream` follows them as server-sent events. Pass these on through your backend, because the browser may not have the key, and close the stream when the customer leaves: a tenant can have 20.

## 7. Deploy again, and roll back

```sh
cargo POST $E/applications/web/deployments '{}'                        # the same image, with the settings of now
cargo GET  $E/applications/web/rollbacks                               # where it can go back to
cargo POST $E/applications/web/rollbacks '{"deployment":"dep_…"}'
cargo PUT  $E/applications/web/automatic-deploys '{"enabled":true}'
```

**A rollback turns automatic deploys off,** so that the next push does not undo it. Show that, with a button to turn them on again. It does not bring back old data or old secrets: show the `notice`.

Changed settings, such as `memoryMiB` or `public`, are used from the next deployment on. A change of variables deploys by itself.

## 8. Delete

| Request | What happens |
|---|---|
| `DELETE …/applications/web/repository` | No more builds. The application keeps running. If `workflowRemoved` is `false`, the customer must delete the workflow, but it can deploy nothing any more |
| `DELETE …/applications/web` | It stops |
| `DELETE …/databases/db` | It stops, and **cannot be undone through the API**. Its data stays in the cluster until the operator removes it |
| `DELETE /v1/tenants/toko` | Only when it has no projects. Deletes all its images for good |

Ask the customer to type the name before the last three. Deleting an application or database takes a while: follow the operation in the answer.

## Errors

```json
{"error":{"code":"over_quota","message":"…","requestId":"…"}}
```

Use `code` in your program. `message` is for people, and can change. Log `requestId`, which finds the request in the log of Kontiner Cargo. The [list of codes](internal/server/openapi.yaml) is at `Error`.

| Answer | What to do |
|---|---|
| `429` | Wait as long as `Retry-After` says. A tenant has 20 requests a second. The entrance has a limit of its own for your whole website, and its answer has no JSON ([limits](README.md#limits)) |
| `503` | The cluster, GitHub, or the registry cannot be reached. Try again with the same `Idempotency-Key` |
| `409` `over_quota` | Show the message, and offer a larger plan. `GET /v1/tenants/toko/quota` says what is left |
| `404` | It does not exist |
| `401` | Your platform key is wrong, expired, or revoked. Tell yourself, not the customer |

## Before you launch

- [ ] The platform key is only on the backend, and every request checks that the user belongs to the tenant.
- [ ] `state` is compared with the session.
- [ ] Every new tenant has a quota.
- [ ] A webhook with a wrong signature gets `401`.
- [ ] You tried a build that fails, a deployment that fails, a protected branch, and a customer who removes the GitHub App.
- [ ] Applications have a domain that is used for nothing else, and not that of your website ([why](README.md#subdomains)).
