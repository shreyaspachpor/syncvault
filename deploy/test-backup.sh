#!/bin/sh
# Backup/restore round trip against a running production stack: register a user through Caddy, take a dump, drop the
# database, restore the dump, and log in again with the same password. Needs the stack up (see docs/operations.md).
#   ENV_FILE=.env.prod sh deploy/test-backup.sh
set -eu

env_file=${ENV_FILE:-.env.prod}
dc() { docker compose -f deploy/docker-compose.prod.yml --env-file "$env_file" "$@"; }
port=$(sed -n 's/^HTTPS_PORT=//p' "$env_file"); port=${port:-443}
domain=$(sed -n 's/^DOMAIN=//p' "$env_file")
base="https://$domain:$port/syncvault.v1.AuthService"
email="backup-test-$(date +%s)@example.test"
dev='{"name":"backup-test","platform":"web"}'
body="{\"email\":\"$email\",\"password\":\"correct horse battery\",\"displayName\":\"Backup Test\",\"device\":$dev}"
call() { curl -ksS -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' -d "$1" "$base/$2"; }

echo "1. register $email"
[ "$(call "$body" Register)" = 200 ] || { echo "register failed" >&2; exit 1; }

echo "2. back up"
dc exec -T backup backup.sh once

echo "3. destroy the database"
dc stop server
dc exec -T postgres psql -U syncvault -d postgres -c 'drop database syncvault with (force)'
if dc exec -T postgres psql -U syncvault -d syncvault -c 'select 1' >/dev/null 2>&1; then
  echo "database still exists" >&2; exit 1
fi

echo "4. restore"
dc exec -T backup restore.sh latest

echo "5. verify"
n=$(dc exec -T postgres psql -U syncvault -d syncvault -Atc "select count(*) from users where email = '$email'")
[ "$n" = 1 ] || { echo "user missing after restore (count=$n)" >&2; exit 1; }
dc up -d --wait server
[ "$(call "{\"email\":\"$email\",\"password\":\"correct horse battery\",\"device\":$dev}" Login)" = 200 ] || { echo "login failed after restore" >&2; exit 1; }
echo "OK: backup, drop, restore, login"
