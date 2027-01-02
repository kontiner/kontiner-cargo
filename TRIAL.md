# The first real trial

This tries Kontiner Cargo with the real GitHub, Harbor, and Kontiner, from a push to a running application. It answers CARGO-7.2, 15.2, 16.4, and 17.3, and tries CARGO-18, 19, and 35. Until now all of this ran only against copies.

Use new machines and test repositories, and nothing that customers use. Do the parts in this order: each one needs those before it. Write what happened in [Results](#results), also when it is not what you expected.

## 1. What you need

| | |
|---|---|
| Machine A, `cargo` | 4 CPU, 8 GB of memory, 60 GB of disk, a public IPv4 address. For Harbor, PostgreSQL, and Kontiner Cargo |
| Machine B, `master` | 2 CPU, 2 GB, 40 GB. The master of Kontiner |
| Machine C, `worker` | 2 CPU, 4 GB, 40 GB. Runs the applications |
| A domain | Two A records to machine A: `cargo.DOMAIN` and `registry.DOMAIN` |
| A GitHub account | It owns the App and two public test repositories |

All with Ubuntu 24.04 on amd64, in one private network. The sizes are estimates, with room to spare: Harbor alone asks for 2 CPU, 4 GB, and 40 GB.

**In the firewall of the provider**, let the internet reach only ports 22, 80, and 443 of A, and 22 of B and C. Between the machines, allow everything. Do not trust `ufw` on A for this: Docker opens its ports past it.

## 2. Kontiner, on B and C

On B:

```sh
curl -fsSL --proto '=https' --proto-redir '=https' https://github.com/kontiner/kontiner/releases/download/v0.1.83/install.sh | sudo sh -s -- master --version v0.1.83
```

If B has several private addresses, add `--address` with the one that A and C reach. At the end it prints a command for a worker: run that on C. Then, on B:

```sh
kt get nodes        # the worker must be Ready
sudo kt master user create cargo --role platform --data-dir /var/lib/kontiner-master --out /root/cargo
sudo tar -C /root/cargo -cf - ca.crt client.crt client.key > cargo-certs.tar && chmod 600 cargo-certs.tar
```

Copy `cargo-certs.tar` to A with `scp`, and delete it on B. Whoever has it controls every tenant, but not the nodes.

## 3. Harbor, on A

Install [Docker Engine](https://docs.docker.com/engine/install/ubuntu/) with the Compose plugin, and [Caddy](https://caddyserver.com/docs/install#debian-ubuntu-raspbian), which gets the certificates. Write `/etc/caddy/Caddyfile`, and run `sudo systemctl reload caddy`:

```
cargo.DOMAIN {
	reverse_proxy 127.0.0.1:8080
}
registry.DOMAIN {
	reverse_proxy 127.0.0.1:8081
}
```

Then Harbor:

```sh
curl -fsSLO https://github.com/goharbor/harbor/releases/download/v2.15.0/harbor-online-installer-v2.15.0.tgz
tar xzf harbor-online-installer-v2.15.0.tgz && cd harbor && cp harbor.yml.tmpl harbor.yml
```

In `harbor.yml`:

- `hostname: registry.DOMAIN`
- `port: 8081` under `http`
- Delete the whole block `https`: Caddy does that.
- `external_url: https://registry.DOMAIN`, without the `#`
- New values for `harbor_admin_password` and the `password` under `database`. Make each with `openssl rand -hex 16`.

```sh
sudo ./install.sh
curl -fsS https://registry.DOMAIN/api/v2.0/ping     # Pong
```

Sign in at `https://registry.DOMAIN` as `admin`. Under Configuration, System Settings, look up "Token Expiration" and write it in the results. Under Clean Up, let garbage collection run every day, **without** "delete untagged artifacts": a build that is run again takes the tag from an image that is still needed.

Now the quota, and the account for Kontiner Cargo. Make it with this command and not on the page, so that it has exactly these permissions:

```sh
cd ~ && umask 077
read -rsp 'Password of admin: ' HARBOR_ADMIN; echo
harbor() { curl -sS -w '\n%{http_code}\n' -u "$1" -X "$2" -H 'Content-Type: application/json' "https://registry.DOMAIN/api/v2.0$3" ${4:+--data-binary "$4"}; }

harbor "admin:$HARBOR_ADMIN" PUT /configurations '{"storage_per_project": 5368709120}'     # 200: 5 GiB for each tenant

harbor "admin:$HARBOR_ADMIN" POST /robots '{"name":"kontiner-cargo","level":"system","duration":-1,"permissions":[
  {"kind":"system","namespace":"/","access":[{"resource":"project","action":"create"},{"resource":"quota","action":"list"},{"resource":"quota","action":"update"}]},
  {"kind":"project","namespace":"*","access":[
    {"resource":"project","action":"read"},{"resource":"project","action":"delete"},{"resource":"quota","action":"read"},
    {"resource":"robot","action":"create"},{"resource":"robot","action":"delete"},
    {"resource":"repository","action":"list"},{"resource":"repository","action":"push"},{"resource":"repository","action":"pull"},{"resource":"repository","action":"delete"},
    {"resource":"artifact","action":"list"},{"resource":"artifact","action":"delete"}]}]}'     # 201
```

The last answer has `name` and `secret`. The secret is not shown again.

**Check 1: may this account make others?** All of this worked with Harbor 2.15.0 in containers on one computer. If a step fails, stop here, and write down its answer.

```sh
read -rsp 'Secret of the robot: ' SECRET; echo
ROBOT='robot$kontiner-cargo:'$SECRET
harbor "$ROBOT" POST /projects '{"project_name":"cargo-probe","metadata":{"public":"false"}}'      # 201
harbor "$ROBOT" GET /projects/cargo-probe/summary                                                  # 200, with "quota" and "hard"
harbor "$ROBOT" GET /projects/cargo-probe                                                          # 200, with "project_id"
harbor "$ROBOT" GET '/quotas?reference=project&reference_id=PROJECT-ID'                            # 200, one quota with "id" and the name cargo-probe
harbor "$ROBOT" PUT /quotas/QUOTA-ID '{"hard":{"storage":1073741824}}'                             # 200. Then the summary says 1073741824
harbor "$ROBOT" POST /robots '{"name":"probe","level":"project","duration":1,"permissions":[{"kind":"project","namespace":"cargo-probe","access":[{"resource":"repository","action":"push"},{"resource":"repository","action":"pull"}]}]}'     # 201, with "id"
harbor "$ROBOT" GET '/projects/cargo-probe/repositories?page=1&page_size=100'                      # 200
harbor "$ROBOT" DELETE /robots/ID                                                                  # 200, with the id from above
harbor "$ROBOT" DELETE /projects/cargo-probe                                                       # 200
```

## 4. The GitHub App

On GitHub: Settings, Developer settings, GitHub Apps, New GitHub App.

- **Name:** any that is free. **Homepage URL:** `https://cargo.DOMAIN`
- **Callback URL:** `https://cargo.DOMAIN/back`. There is no such page, and that is fine: you copy the values from the address bar.
- Turn on **Request user authorization (OAuth) during installation**.
- **Webhook:** active, `https://cargo.DOMAIN/github/webhook`, with a secret from `openssl rand -hex 32`
- **Repository permissions:** Actions: read. Contents: read and write. Workflows: read and write. Pull requests: read and write. Metadata: read is there already. Nothing else.
- **Events:** Workflow run, and Pull request
- **Where can it be installed:** only on this account

Then make a client secret and a private key, and copy the `.pem` file to A.

## 5. Kontiner Cargo, on A

On your own computer, in this repository:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bin/kontiner-cargo-trial ./cmd/kontiner-cargo
scp bin/kontiner-cargo-trial MACHINE-A:kontiner-cargo
```

On A:

```sh
umask 077; mkdir -p ~/trial/certs && cd ~/trial && mv ~/kontiner-cargo . && mv ~/*.private-key.pem github.pem
tar -C certs -xf ~/cargo-certs.tar && rm ~/cargo-certs.tar
mv certs/client.crt certs/tls.crt && mv certs/client.key certs/tls.key
DB=$(openssl rand -hex 16)
sudo docker run -d --name cargo-db --restart unless-stopped -p 127.0.0.1:5432:5432 -v cargo-db:/var/lib/postgresql/data -e POSTGRES_PASSWORD="$DB" postgres:17-alpine
cat > env <<END
export KONTINER_CARGO_LISTEN='127.0.0.1:8080'
export KONTINER_CARGO_DATABASE_URL='postgres://postgres:$DB@127.0.0.1/postgres?sslmode=disable'
export KONTINER_CARGO_KONTINER_URL='https://PRIVATE-ADDRESS-OF-B:9433'
export KONTINER_CARGO_KONTINER_CERTS='$HOME/trial/certs'
export KONTINER_CARGO_URL='https://cargo.DOMAIN'
export KONTINER_CARGO_GITHUB_APP='NAME-IN-THE-ADDRESS-OF-THE-APP'
export KONTINER_CARGO_GITHUB_CLIENT_ID=''
export KONTINER_CARGO_GITHUB_CLIENT_SECRET=''
export KONTINER_CARGO_GITHUB_PRIVATE_KEY_FILE='$HOME/trial/github.pem'
export KONTINER_CARGO_GITHUB_WEBHOOK_SECRET=''
export KONTINER_CARGO_HARBOR_URL='https://registry.DOMAIN'
export KONTINER_CARGO_HARBOR_USER='robot\$kontiner-cargo'
export KONTINER_CARGO_HARBOR_PASSWORD=''
END
```

Fill in `env` with an editor. Keep the single quotes: the name of the robot has a `$`. Then start it in a terminal of its own, such as in `tmux`, because its log matters here:

```sh
cd ~/trial && . ./env && ./kontiner-cargo 2>&1 | tee -a log.json
```

In another terminal on A:

```sh
cd ~/trial && . ./env
KEY=$(./kontiner-cargo platform-key create trial 720h)
api() { curl -sS -w '\n%{http_code}\n' -X "$1" -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' "https://cargo.DOMAIN$2" ${3:+--data-binary "$3"}; }
T=/v1/tenants/trial; E=$T/projects/shop/environments/production; A=$E/applications

curl -sS https://cargo.DOMAIN/readyz                            # 200
api POST /v1/tenants '{"name":"trial"}'                         # 201
api POST $T/projects '{"name":"shop"}'                          # 201
api POST $T/projects/shop/environments '{"name":"production"}'  # 201
api POST $A '{"name":"docker"}'                                 # 201
api POST $A '{"name":"railpack"}'                               # 201
```

## 6. Two test repositories

Make two public repositories, `trial-docker` and `trial-railpack`, with these files on `main`.

`trial-docker`:

```sh
cat > server.js <<'END'
const text = 'docker 1'
console.log('start', text)
require('http').createServer((_, r) => r.end(text)).listen(process.env.PORT)
END
cat > Dockerfile <<'END'
FROM node:24-alpine
COPY server.js /
USER node
CMD ["node", "/server.js"]
END
```

`trial-railpack`, which has no Dockerfile and puts a variable into a file while it is built, as a frontend does:

```sh
cat > package.json <<'END'
{"name":"trial","version":"1.0.0","private":true,"engines":{"node":"24"},
 "scripts":{"build":"node build.js","start":"node server.js"}}
END
cat > build.js <<'END'
require('fs').writeFileSync('built.json', JSON.stringify({ api: process.env.API_URL }))
END
cat > server.js <<'END'
const text = require('fs').readFileSync('built.json', 'utf8')
console.log('start', text)
require('http').createServer((_, r) => r.end(text)).listen(process.env.PORT)
END
npm install --package-lock-only
```

## 7. The checks

**Check 2: link GitHub (15.2).**

```sh
api POST $T/github/links
```

Open `installUrl` in a browser, choose **Only select repositories**, and pick the two. GitHub sends you to `https://cargo.DOMAIN/back?…`, which shows an error page. Write down the *names* of the values in the address, such as `code`, `installation_id`, `setup_action`, and `state`. Then, within a few minutes:

```sh
api POST $T/github/installations '{"state":"…","code":"…","installationId":NUMBER}'     # 201
```

- If `state` is not in the address, write that down, and use the one from the first answer.
- A code works once. For a new one, open `authorizeUrl` from the first answer, with `&` in place of `\u0026`.
- To see how GitHub answers a wrong code: ask for a new link, and send it with `"code":"wrong"`. It must be an error that a customer can understand, and not a 500.

**Check 3: a Dockerfile, from push to running (16.4, 17.3, 18).**

```sh
api PUT $A/docker/repository '{"installationId":NUMBER,"repository":"ACCOUNT/trial-docker"}'     # 200
api GET $A/docker/builds            # queued, running, then succeeded, with a deployment
api GET $A/docker/status            # "ready":1
api GET $A/docker/logs              # start docker 1
```

The first build starts by itself. In its log on GitHub, the step "Build and push" must end with "Kontiner Cargo deploys this as dep_…". If it says that the commit is **not the newest**, then `workflow_sha` is not what we think (17.3).

In Harbor, the project `cargo-trial` must have the repository `shop/production/docker`. Under Robot Accounts of the project, the one named `build-…` must be gone after the build, and the one that the application pulls with must be there.

**Check 4: Railpack and a variable for the build (17.3, 35).** The variable comes first, so that the first build has it.

```sh
api PATCH $A/railpack/variables '{"set":[{"name":"API_URL","value":"https://one.example.com/?a=1&b=2","secret":false,"build":true}]}'     # 200, with a notice
api PUT $A/railpack/repository '{"installationId":NUMBER,"repository":"ACCOUNT/trial-railpack"}'
api GET $A/railpack/logs            # start {"api":"https://one.example.com/?a=1&b=2"}
```

Change the value to `https://two.example.com`. The application starts again, but its log still says `one`. Then run the workflow on GitHub with "Run workflow": now it says `two`.

**Check 5: only the newest commit deploys itself (18).** In `trial-docker`, push `docker 2`, wait until it runs, then push `docker 3`, and wait again. On GitHub, open the run of `docker 2`, and choose "Re-run all jobs". It must end with "Its commit was not the newest of the branch any more", and `docker 3` must still run.

**Check 6: roll back.**

```sh
api GET $A/docker/rollbacks                                     # the earlier deployments
api POST $A/docker/rollbacks '{"deployment":"dep_…"}'           # 202; the log says docker 2 or docker 1
api PUT $A/docker/automatic-deploys '{"enabled":true}'          # a rollback turned them off
```

**Check 7: a protected branch (17.3).** In `trial-docker`, make a branch `locked`, and a rule for it under Settings, Rules, Rulesets, that requires a pull request. Then:

```sh
api PUT $A/docker/repository '{"installationId":NUMBER,"repository":"ACCOUNT/trial-docker","branch":"locked"}'
```

The answer must have `pullRequest`, the address of a pull request with the workflow. Before it is merged, no build runs. Merge it on GitHub: a build must start, and `api GET $A/docker/repository` must no longer have `pullRequest`. (Until v0.1.4 this was an error, which is what the results below are about.)

**Check 8: webhooks of GitHub (18).** In the settings of the App, under Advanced, the deliveries must have the answer 204.

**Check 9: delete everything (19).** This deletes the images for good, and the name `trial` stays taken.

```sh
api DELETE $A/docker; api DELETE $A/railpack                    # 202
api GET $A                                                      # repeat until it is empty
api DELETE $E; api DELETE $T/projects/shop                      # 204 each
api DELETE "$T?deleteImages=true"                               # 202, "images":"deleting"
api GET /v1/deleted-tenants/trial                               # "images":"deleted" within two minutes
```

Then the project `cargo-trial` must be gone from Harbor. The workflows must be gone from the two repositories.

Not tried here: that images are deleted after 24 hours, and that the accounts to pull are replaced after 30 days. For the first, leave everything on for two days before check 9, with more than six builds of `docker`, and look at Harbor again.

## 8. When something fails

- `log.json` has a line for each problem. Search it for `"level":"ERROR"` and `"level":"WARN"`.
- Each error of the API has a `requestId`, which is in the log too.
- A build says on GitHub why Kontiner Cargo refused it, in the step "Build and push".
- `kt get nodes` on B says whether the worker is there.

The log should have no secrets. Look through it anyway before you share it.

## 9. Afterwards

Delete the App on GitHub, the two repositories, and the three machines, or keep them for the next trial. If you keep them, do not leave the terminal with `KEY` open.

## Results

Harbor 2.15.0, "Token Expiration" 30 minutes, 2027-01-01 and 2027-01-02. Kontiner Cargo v0.1.1, Kontiner v0.1.84.

This did not use three new machines. Harbor ran on the master of an existing cluster with two nodes, behind Caddy on port 5443, because 443 belonged to the entrance. Kontiner Cargo ran in the cluster, from `kt setup cargo`, and not as in part 5. No domain for applications was set, so the applications were looked at by their log and status, not by an address.

| Check | Ticket | Worked? | What was different |
|---|---|---|---|
| 1 The account of Harbor makes others | 16.4 | Yes | Nothing: 201, 200, 200, 200, 200, 201, 200, 200, 200 |
| 2 Link GitHub: names in the address, a wrong code | 15.2 | Yes | The address had `code`, `installation_id`, `setup_action`, and `state`. From `authorizeUrl` it had `code`, `iss`, and `state`. A wrong code gave 400 and "the code is wrong, expired, or used: send the customer to GitHub again" |
| 3 Dockerfile, from push to running | 16.4, 17.3, 18 | Yes | The first build took 2 minutes and 16 seconds, mostly to push: one layer of 57 MB took 104 seconds. The account of the build was gone afterwards |
| 4 Railpack, a variable for the build | 17.3, 35 | Yes | Still `one` after the change, and `two` after the next build |
| 5 Only the newest commit | 18 | Yes | The list of builds then no longer said that `docker 2` was deployed before (CARGO-37) |
| 6 Roll back | 12 | Yes | `current` named the earlier deployment until the rollback had finished |
| 7 Protected branch | 17.3 | Yes | 400, which says that the rules of the branch must let the App write to it. `main` stayed connected |
| 8 Webhooks of GitHub | 18 | Yes | 204 for each event that was looked at. Only the first ping got 404, from before the install |
| 9 Delete everything | 19 | Yes | The images were deleted after 33 seconds. A branch made from `main`, such as `locked`, keeps its copy of the workflow |

Found on the way:

- The first `kt setup cargo` failed, because Kontiner Cargo did not wait for its database (CARGO-38).
- It also needed `--image`, because the organization has a new name on GitHub (CARGO-39, K-25).
- GitHub's page to install the App starts with "All repositories". Tell customers to choose "Only select repositories".
- An entrance or proxy that ends a request after 60 seconds breaks the push of large layers. Traefik did that here, so Harbor got a port of its own.

Not tried: the two things named under check 9, a public address of an application, and the pull on the second node.
