#!/bin/sh
# Runs a command with an empty PostgreSQL that keeps its data in memory, and
# removes it afterwards. Uses KONTINER_CARGO_TEST_DATABASE_URL if it is set.
set -eu

if [ -z "${KONTINER_CARGO_TEST_DATABASE_URL:-}" ]; then
	id=$(docker run -d --rm --tmpfs /var/lib/postgresql/data -e POSTGRES_PASSWORD=test \
		-p 127.0.0.1::5432 postgres:17-alpine -c fsync=off -c max_connections=500)
	trap 'docker rm -f "$id" >/dev/null' EXIT
	trap 'exit 1' INT TERM
	# Over TCP: while the image sets itself up, it answers on its socket only.
	n=0
	until docker exec "$id" pg_isready -q -h 127.0.0.1 -U postgres; do
		n=$((n + 1))
		[ "$n" -lt 150 ] || { echo "PostgreSQL did not start" >&2; exit 1; }
		sleep 0.2
	done
	address=$(docker port "$id" 5432/tcp | head -n 1)
	export KONTINER_CARGO_TEST_DATABASE_URL="postgres://postgres:test@$address/postgres?sslmode=disable"
fi
"$@"
