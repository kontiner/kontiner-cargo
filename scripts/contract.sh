#!/bin/sh
# Runs kontinertest.Contract against the real master of the Kontiner version
# in go.mod, inside a test of a temporary copy of it. No cluster is needed.
set -eu
cd "$(dirname "$0")/.."

go mod download github.com/savana-id/kontiner
source=$(go list -m -f '{{.Dir}}' github.com/savana-id/kontiner)
copy=$(mktemp -d)
trap 'rm -rf "$copy"' EXIT
trap 'exit 1' INT TERM

cp -R "$source/." "$copy"
chmod -R u+w "$copy"
mkdir "$copy/sdk/kontinertest"
cp internal/kontiner/kontinertest/contract.go "$copy/sdk/kontinertest/"
cat >"$copy/sdk/cargo_contract_test.go" <<'EOF'
package sdk_test

import (
	"testing"

	"github.com/savana-id/kontiner/internal/ca"
	"github.com/savana-id/kontiner/sdk/kontinertest"
)

func TestCargoContract(t *testing.T) {
	kontinertest.Contract(t, startCluster(t).client(t, "cargo", ca.RoleOperator), "shop", "registry.lab.example/web:1")
}
EOF
cd "$copy"
# -v, to see that the test ran.
go test -count=1 -v -run '^TestCargoContract$' ./sdk >"$copy/out" 2>&1 || { cat "$copy/out"; exit 1; }
grep '^--- PASS: TestCargoContract' "$copy/out"
