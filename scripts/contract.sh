#!/bin/sh
# Compares the Kontiner of the tests with the real master of the version in
# go.mod, and deploys to that with the real program. This happens in a test of
# a temporary copy of Kontiner, so no cluster is needed, and no container runs.
set -eu
cd "$(dirname "$0")/.."

if [ -z "${KONTINER_CARGO_TEST_DATABASE_URL:-}" ]; then
	exec scripts/with-postgres.sh "$0"
fi

go mod download github.com/savana-id/kontiner
source=$(go list -m -f '{{.Dir}}' github.com/savana-id/kontiner)
copy=$(mktemp -d)
trap 'rm -rf "$copy"' EXIT
trap 'exit 1' INT TERM

cp -R "$source/." "$copy"
chmod -R u+w "$copy"
mkdir "$copy/sdk/kontinertest"
cp internal/kontiner/kontinertest/contract.go "$copy/sdk/kontinertest/"
cp scripts/contract_test.go.txt "$copy/sdk/cargo_contract_test.go"
go build -o "$copy/kontiner-cargo" ./cmd/kontiner-cargo
export CARGO_PROGRAM="$copy/kontiner-cargo"

cd "$copy"
# -v, to see that the tests ran.
go test -count=1 -v -run '^TestCargo' ./sdk >"$copy/out" 2>&1 || { cat "$copy/out"; exit 1; }
grep '^--- PASS: TestCargoContract' "$copy/out"
grep '^--- PASS: TestCargoProgram' "$copy/out"
