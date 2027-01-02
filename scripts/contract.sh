#!/bin/sh
# Compares the Kontiner of the tests with the real master of the version in
# go.mod, and deploys to that with the real program. This happens in a test of
# a temporary copy of Kontiner, so no cluster is needed, and no container runs.
# Older logs are read from a real Loki, and the PostgreSQL that customers get
# runs in a container, as does the image of Kontiner Cargo.
set -eu
cd "$(dirname "$0")/.."

if [ -z "${KONTINER_CARGO_TEST_DATABASE_URL:-}" ]; then
	exec scripts/with-postgres.sh "$0"
fi

copy=$(mktemp -d)
loki=
trap 'rm -rf "$copy"; [ -z "$loki" ] || docker rm -f "$loki" >/dev/null' EXIT
trap 'exit 1' INT TERM

# First, because it takes a while to be ready.
loki=$(docker run -d --rm --tmpfs /loki:uid=10001 -p 127.0.0.1::3100 grafana/loki:3.7.0)
KONTINER_CARGO_TEST_LOKI_URL="http://$(docker port "$loki" 3100/tcp | head -n 1)"
export KONTINER_CARGO_TEST_LOKI_URL

go mod download github.com/savana-id/kontiner
source=$(go list -m -f '{{.Dir}}' github.com/savana-id/kontiner)
cp -R "$source/." "$copy"
chmod -R u+w "$copy"
mkdir "$copy/sdk/kontinertest" "$copy/internal/cargokontiner"
cp internal/kontiner/kontiner.go "$copy/internal/cargokontiner/"
sed 's|github.com/kontiner/kontiner-cargo/internal/kontiner"|github.com/savana-id/kontiner/internal/cargokontiner"|' internal/kontiner/kontinertest/contract.go >"$copy/sdk/kontinertest/contract.go"
cp scripts/contract_test.go.txt "$copy/sdk/cargo_contract_test.go"
# The worker of these tests has no volumes. Give it some, in plain directories.
sed -i -e 's|syncer := &agent.Syncer{|&Volumes: \&agent.LocalVolumes{Store: volume.NewStore(filepath.Join(wdir, "volumes"), volume.DirSubvolumer{}), Node: "w1"}, |' \
	-e 's|^import (|&\n\t"path/filepath"\n\t"github.com/savana-id/kontiner/internal/volume"|' "$copy/sdk/integration_test.go"
go build -o "$copy/kontiner-cargo" ./cmd/kontiner-cargo
export CARGO_PROGRAM="$copy/kontiner-cargo"
export CARGO_INSTALL="$PWD/install/box.yaml"

# At the same time as the rest, because it builds the image.
KONTINER_CARGO_TEST_DOCKER=1 go test -count=1 -v -run '^TestImage$' ./install >"$copy/image" 2>&1 &
image=$!

# While Loki starts.
KONTINER_CARGO_TEST_DOCKER=1 go test -count=1 -v -run '^Test(Postgres|Templates)InAContainer$' ./internal/application >"$copy/out" 2>&1 || { cat "$copy/out"; exit 1; }

n=0
until curl -fs "$KONTINER_CARGO_TEST_LOKI_URL/ready" >/dev/null; do
	n=$((n + 1))
	[ "$n" -lt 240 ] || { echo "Loki did not start" >&2; docker logs "$loki" 2>&1 | tail -n 20 >&2; exit 1; }
	sleep 0.25
done

# -v, to see that the tests ran.
go test -count=1 -v -run '^TestHistory' ./internal/logs >>"$copy/out" 2>&1 || { grep -vE 'audit:|"msg":"request"' "$copy/out"; exit 1; }
(cd "$copy" && go test -count=1 -v -run '^TestCargo' ./sdk) >>"$copy/out" 2>&1 || { grep -vE 'audit:|"msg":"request"' "$copy/out"; exit 1; }
wait "$image" || { cat "$copy/image"; exit 1; }
cat "$copy/image" >>"$copy/out"
for test in TestImage TestCargoInstall TestPostgresInAContainer TestHistoryPages TestCargoContract TestCargoProgram; do
	grep "^--- PASS: $test" "$copy/out"
done
