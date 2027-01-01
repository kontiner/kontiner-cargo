#!/bin/sh
# Tests next-release.sh in a temporary repository.
set -eu
script=$(cd "$(dirname "$0")" && pwd)/next-release.sh
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
cd "$dir"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
git init -q
git config user.name test
git config user.email test@example.com

commit() { # FILE
	mkdir -p "$(dirname "$1")"
	echo "$1" >>"$1"
	git add .
	git commit -q -m "$1"
}
want() { # WHEN TAG
	got=$("$script")
	[ "$got" = "$2" ] || { echo "$1: got '$got', want '$2'" >&2; exit 1; }
}

commit main.go
want "the first" v0.1.0
git tag v0.1.0
want "released already" ""
commit README.md
commit docs/guide.md
want "only documentation" ""
commit install/box.yaml
want "code" v0.1.1
git tag v0.1.9
commit main.go
want "after 9" v0.1.10
git tag v0.1.10
git tag v0.1.11-rc.1
git tag v1
commit main.go
want "other tags do not count" v0.1.11
git tag v0.1.11
git checkout -q HEAD~1
commit main.go
git checkout -q v0.1.10
want "an older commit" ""
