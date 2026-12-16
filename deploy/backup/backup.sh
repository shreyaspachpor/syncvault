#!/bin/sh
# backup.sh once   take one dump now
# backup.sh loop   take one every day at BACKUP_AT (UTC, HH:MM), forever
# Dumps are custom-format (pg_restore), named syncvault-<UTC timestamp>.dump, kept BACKUP_RETENTION_DAYS days in
# /backups, and uploaded to BACKUP_S3_BUCKET at BACKUP_S3_ENDPOINT when both are set.
set -eu

dir=${BACKUP_DIR:-/backups}
keep=${BACKUP_RETENTION_DAYS:-14}

backup_once() {
  name="syncvault-$(date -u +%Y%m%dT%H%M%SZ).dump"
  pg_dump -Fc -f "$dir/$name.tmp"
  mv "$dir/$name.tmp" "$dir/$name" # a half-written dump never has a final name
  echo "backup: wrote $dir/$name ($(wc -c <"$dir/$name") bytes)"
  if [ -n "${BACKUP_S3_ENDPOINT:-}" ] && [ -n "${BACKUP_S3_BUCKET:-}" ]; then
    # curl signs the request itself, so no AWS CLI is needed.
    curl -fsS --aws-sigv4 "aws:amz:${BACKUP_S3_REGION:-us-east-1}:s3" \
      --user "${BACKUP_S3_ACCESS_KEY}:${BACKUP_S3_SECRET_KEY}" \
      -T "$dir/$name" "${BACKUP_S3_ENDPOINT%/}/${BACKUP_S3_BUCKET}/$name"
    echo "backup: uploaded to $BACKUP_S3_BUCKET"
  fi
  find "$dir" -name 'syncvault-*.dump' -mtime "+$keep" -print -delete | sed 's/^/backup: pruned /'
}

case "${1:-loop}" in
once) backup_once ;;
loop)
  at=${BACKUP_AT:-03:00}
  while :; do
    now=$(date -u +%s)
    next=$(date -u -d "$(date -u +%F) $at:00" +%s)
    [ "$next" -gt "$now" ] || next=$((next + 86400))
    echo "backup: next run in $((next - now))s (at $at UTC)"
    sleep $((next - now))
    backup_once || echo "backup: FAILED" >&2
  done
  ;;
*) echo "usage: backup.sh once|loop" >&2; exit 2 ;;
esac
