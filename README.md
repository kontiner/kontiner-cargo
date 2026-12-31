# Kontiner Cargo

An API, with MCP, to deploy applications from GitHub on [Kontiner](https://github.com/savana-id/kontiner). It has no web interface: bring your own.

**Status: just started, not usable yet.** Only the empty server is built. See the [plan](PLAN.md) and the [tasks](TASKS.md).

## Develop

You need Go (the version in `go.mod`) and GNU Make.

```sh
make check               # format, vet, tests, build: the same as CI
bin/kontiner-cargo       # serves on port 8080
```

| Setting | Default | |
|---|---|---|
| `KONTINER_CARGO_LISTEN` | `:8080` | Address to listen on, with plain HTTP |
| `KONTINER_CARGO_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, or `error` |
| `KONTINER_CARGO_STOP_TIMEOUT` | `20s` | How long running requests may take to finish on a stop |

`/healthz` says that the program runs, and `/readyz` that it takes requests.
