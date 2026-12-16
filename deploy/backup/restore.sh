#!/bin/sh
# restore.sh <dump file | latest>
# Replaces the whole syncvault database with the dump. Stop the API server first (docker compose stop server);
# any remaining connections are terminated.
set -eu

dir=${BACKUP_DIR:-/backups}
src=${1:?usage: restore.sh <dump file | latest>}
if [ "$src" = latest ]; then
  src=$(ls -1 "$dir"/syncvault-*.dump | sort | tail -1)
fi
[ -f "$src" ] || src="$dir/$src"
[ -f "$src" ] || { echo "restore: no such dump: $src" >&2; exit 1; }

db=${PGDATABASE:-syncvault}
echo "restore: replacing database $db from $src"
# Connect to the maintenance database: you cannot drop the one you are in.
psql -d postgres -v ON_ERROR_STOP=1 \
  -c "select pg_terminate_backend(pid) from pg_stat_activity where datname = '$db' and pid <> pg_backend_pid()" \
  -c "drop database if exists \"$db\"" \
  -c "create database \"$db\""
pg_restore -d "$db" --no-owner --exit-on-error "$src"
echo "restore: done"
