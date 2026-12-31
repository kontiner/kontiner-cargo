#!/bin/sh
# Compares the Kontiner of the tests with the real master of the version in
# go.mod, and deploys to that with the real program. This happens in a test of
# a temporary copy of Kontiner, so no cluster is needed, and no container runs.
# Older logs are read from a real Loki.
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
mkdir "$copy/sdk/kontinertest"
cp internal/kontiner/kontinertest/contract.go "$copy/sdk/kontinertest/"
cp scripts/contract_test.go.txt "$copy/sdk/cargo_contract_test.go"
go build -o "$copy/kontiner-cargo" ./cmd/kontiner-cargo
export CARGO_PROGRAM="$copy/kontiner-cargo"

n=0
until curl -fs "$KONTINER_CARGO_TEST_LOKI_URL/ready" >/dev/null; do
	n=$((n + 1))
	[ "$n" -lt 240 ] || { echo "Loki did not start" >&2; docker logs "$loki" 2>&1 | tail -n 20 >&2; exit 1; }
	sleep 0.25
done

# -v, to see that the tests ran.
go test -count=1 -v -run '^TestHistory' ./internal/logs >"$copy/out" 2>&1 || { grep -vE 'audit:|"msg":"request"' "$copy/out"; exit 1; }
(cd "$copy" && go test -count=1 -v -run '^TestCargo' ./sdk) >>"$copy/out" 2>&1 || { grep -vE 'audit:|"msg":"request"' "$copy/out"; exit 1; }
for test in TestHistoryPages TestCargoContract TestCargoProgram; do
	grep "^--- PASS: $test" "$copy/out"
done
