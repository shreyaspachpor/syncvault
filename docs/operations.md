# Operations

How to run, back up, restore, upgrade and re-key a production SyncVault on one VM. The stack is `deploy/docker-compose.prod.yml`; ADR 0011 explains the choices.

All commands run from the repo root on the VM. Shorthand used below:

```sh
dc="docker compose -f deploy/docker-compose.prod.yml --env-file .env.prod"
```

## First deploy

1. Point an A (and AAAA) record for your domain at the VM; open ports 80 and 443 (443/udp for HTTP/3).
2. `cp .env.prod.example .env.prod`, set `DOMAIN`, `WEB_ORIGIN` (`https://<DOMAIN>`), and every value marked CHANGE (`openssl rand -base64 36` makes a good secret).
3. `$dc up -d --build --wait`. Caddy requests the certificate on first start; follow it with `$dc logs -f caddy`.
4. Check `https://<DOMAIN>/healthz` and sign up.

Only Caddy is published. Postgres, SeaweedFS, Valkey and Prometheus stay on the compose network; Grafana listens on `127.0.0.1:${GRAFANA_PORT}` only, so reach it with `ssh -L 3000:localhost:3000 <vm>` and open http://localhost:3000. Caddy answers 404 for `/metrics` and `/readyz`.

Keep `caddy_data` (certificates) and the `postgres`, `seaweedfs` and `backups` volumes: `down -v` deletes them.

## Backups

The `backup` service runs `pg_dump -Fc` every day at `BACKUP_AT` (UTC) and writes `syncvault-<timestamp>.dump` to the `backups` volume. Dumps older than `BACKUP_RETENTION_DAYS` are deleted. Its healthcheck turns unhealthy if no dump is newer than 26 hours. If `BACKUP_S3_ENDPOINT` and `BACKUP_S3_BUCKET` are set, each dump is also uploaded there (the bucket must exist). Use a bucket outside the VM, not the in-stack SeaweedFS.

- Take one now: `$dc exec backup backup.sh once`
- List: `$dc exec backup ls -l /backups`
- Copy one out: `docker cp "$($dc ps -q backup)":/backups/<file> .`

What is and is not covered: the dump holds all metadata (accounts, files, versions, chunk lists, shares, links). The chunk bytes live in SeaweedFS (the `seaweedfs` volume) and are not in the dump. Without them a restored database points at missing chunks, so back up that volume too (snapshot the VM disk, or replicate the bucket) if the data matters. Restoring a dump over a store that still has the chunks is complete.

## Restore

Replaces the whole database with a dump. Takes the API down for the duration.

```sh
$dc stop server
$dc exec backup restore.sh latest          # or a file name from /backups
$dc up -d --wait server
```

`restore.sh` terminates remaining connections, drops and recreates the `syncvault` database, and runs `pg_restore --exit-on-error`. To restore a dump that is off the VM, `docker cp` it into `/backups` of the backup container first.

`deploy/test-backup.sh` proves the round trip on a running stack: it registers a user, takes a dump, stops the server, drops the database, restores, and checks the user exists and can log in again. Run it after changing anything in `deploy/backup/`: `sh deploy/test-backup.sh` (set `ENV_FILE` if not `.env.prod`). Do not run it on a production stack with live users; it stops the API for a few seconds.

## Monthly traffic cap

AWS charges for data sent above a free 100 GB a month. `deploy/egress-cap.sh` runs every minute (systemd timer) on the host, adds the growth of the default interface's `tx_bytes` to a per-UTC-month total in `/var/lib/syncvault/egress.state` (`<month> <total bytes> <last tx_bytes>`), and at `LIMIT_GB` (default 80, decimal GB) runs `docker compose ... stop caddy`. The site stays down, and the script stops caddy again if someone restarts it, until the next month, when the script starts caddy again, but only if it was the one that stopped it (marker `/var/lib/syncvault/caddy-stopped-by-cap`). It also limits the interface to 100 Mbit/s with `tc tbf` (re-applied after reboots), so a minute adds at most about 0.75 GB: the total can pass the limit by roughly that much, about 81.5 GB worst case with a late timer tick.

Failure choices: a corrupt state file is moved to `egress.state.corrupt`, logged, and treated as "cap reached" (usage unknown, money at stake). A missing state file starts the month at the bytes sent since boot (an overcount). A missing interface, unreadable counter, `tc` or docker error is logged and the run fails, but the site is left as it is: those say nothing about usage, and a flaky check must not take the site down.

Install (as root on the VM, from `/opt/syncvault`):

```sh
cp deploy/egress-cap.service deploy/egress-cap.timer /etc/systemd/system/
systemctl daemon-reload
systemctl enable --now egress-cap.timer
systemctl start egress-cap.service && journalctl -u egress-cap.service -n 5   # first run
```

- This month's total: `awk '{printf "%s: %.2f GB\n", $1, $2/1e9}' /var/lib/syncvault/egress.state`. Events (limit reached, restart, errors): `journalctl -u egress-cap.service`.
- Raise the limit: `systemctl edit egress-cap.service`, add `[Service]` and `Environment=LIMIT_GB=90`, save. Within a minute the script sees the total is under the limit and starts caddy again. Without raising it, a manual `$dc start caddy` is undone at the next run.
- Reset a wrong total: delete `egress.state` (the month then restarts at the bytes sent since boot).
- Test: `sh deploy/test-egress-cap.sh` (stubs docker, tc and date; safe anywhere).

AWS counts slightly differently (its own metering, other traffic types, its own month boundaries), so this is a safety margin of about 20 GB, not a meter. Check the AWS billing page now and then.

## Upgrade

```sh
git pull
$dc exec backup backup.sh once     # safety net before migrations
$dc up -d --build --wait
```

The server applies new database migrations on start. Rolling back code after a migration needs a restore of the pre-upgrade dump. Image tags are pinned in the compose file; bump them deliberately, and read the release notes first (Postgres major versions need a dump and restore into a fresh volume).

To run a released server image instead of building, push is done by the release workflow to `ghcr.io/<owner>/syncvault-server`; swap `build:` for `image:` in the `server` service if you prefer.

## Rotate secrets

Change the value in `.env.prod`, then `$dc up -d` (compose recreates the affected containers).

- `JWT_SECRET`: all access tokens become invalid and users are signed in again through their refresh cookie. Public-link unlock cookies reset too.
- `GRAFANA_ADMIN_PASSWORD`: only applies to a fresh Grafana volume. For an existing one: `$dc exec grafana grafana cli admin reset-admin-password <new>`.
- `POSTGRES_PASSWORD`: also set it in Postgres, then recreate: `$dc exec postgres psql -U syncvault -c "alter user syncvault password '<new>'"`, edit `.env.prod`, `$dc up -d`.
- `S3_ACCESS_KEY` / `S3_SECRET_KEY`: SeaweedFS reads them at startup, so `$dc up -d` recreates both SeaweedFS and the server with the new pair. Existing objects stay.
- `BACKUP_S3_*`: edit and `$dc up -d backup`.

## Troubleshooting

- Certificate not issued: `$dc logs caddy`. The usual causes are DNS not yet pointing at the VM or ports 80/443 blocked. Let's Encrypt rate-limits failures; for experiments use `TLS_MODE=internal`.
- Uploads fail with 403 from the store: `WEB_ORIGIN` does not match the URL in the browser. Presigned URLs are signed for that exact origin.
- `$dc ps` shows what is unhealthy; `$dc logs server` is JSON, one event per line.
