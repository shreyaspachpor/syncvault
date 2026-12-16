# Nightly pg_dump sidecar. postgres:18-alpine brings a matching pg_dump/pg_restore.
FROM postgres:18-alpine
RUN apk add --no-cache curl tzdata
COPY backup.sh restore.sh /usr/local/bin/
RUN chmod +x /usr/local/bin/backup.sh /usr/local/bin/restore.sh && mkdir /backups && chown postgres /backups
USER postgres
# The healthcheck fails when the newest dump is older than 26 hours (a missed nightly run).
HEALTHCHECK --interval=1h --timeout=5s --start-period=26h \
  CMD test -n "$(find /backups -name 'syncvault-*.dump' -mmin -1560 | head -1)" || exit 1
CMD ["backup.sh", "loop"]
