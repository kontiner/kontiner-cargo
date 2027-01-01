#!/bin/sh
# Backs up a Harbor on this machine with restic. HARBOR.md says how to use it.
set -eu
umask 077

harbor=${HARBOR_DIR:?the directory with harbor.yml}
data=$(sed -n 's/^data_volume: *//p' "$harbor/harbor.yml")
[ -d "$data/registry" ] || { echo "no images in $data/registry" >&2; exit 1; }

# The database first: an image that is pushed meanwhile is then only in the
# files, and not the other way round.
mkdir -p "$data/backup"
docker exec harbor-db pg_dump -U postgres -Fc registry >"$data/backup/registry.dump.new"
mv "$data/backup/registry.dump.new" "$data/backup/registry.dump"

restic backup --tag harbor "$harbor/harbor.yml" "$data/secret" "$data/backup/registry.dump" "$data/registry"
restic forget --tag harbor --group-by tags --keep-daily 7 --keep-weekly 4 --prune
