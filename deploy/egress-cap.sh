#!/bin/sh
# Monthly cap on bytes sent by this host (AWS bills outbound traffic above 100 GB/month).
# Run every minute by egress-cap.timer. Counts tx_bytes of the default interface per UTC month,
# stops the caddy container at LIMIT_GB (decimal GB) and caps the interface at SPEED_MBIT with tc.
# Settings come from the environment; defaults are for the production host.
set -u
LIMIT_GB=${LIMIT_GB:-80}
SPEED_MBIT=${SPEED_MBIT:-100}
STATE_DIR=${STATE_DIR:-/var/lib/syncvault}
DEPLOY_DIR=${DEPLOY_DIR:-/opt/syncvault}
SYS_NET=${SYS_NET:-/sys/class/net}
state=$STATE_DIR/egress.state
marker=$STATE_DIR/caddy-stopped-by-cap # exists only while caddy was stopped by this script

log() { echo "egress-cap: $*"; }
# Failures that say nothing about usage (no interface, docker down, tc error) never close the site.
die() { log "ERROR: $*"; exit 1; }
isnum() { case $1 in '' | *[!0-9]*) return 1 ;; esac; }
dc() { (cd "$DEPLOY_DIR" && docker compose -f deploy/docker-compose.prod.yml --env-file .env.prod "$@"); }

isnum "$LIMIT_GB" && isnum "$SPEED_MBIT" || die "LIMIT_GB and SPEED_MBIT must be whole numbers"
limit=$((LIMIT_GB * 1000000000))
IF=${IFACE:-$(ip route show default 2>/dev/null | awk '{for (i = 1; i < NF; i++) if ($i == "dev") {print $(i + 1); exit}}')}
[ -n "$IF" ] || die "no default network interface"
rc=0

# Speed limit, set again after every reboot (tc settings do not survive one).
if ! tc qdisc show dev "$IF" 2>/dev/null | grep -q "tbf.* rate ${SPEED_MBIT}Mbit"; then
	if tc qdisc replace dev "$IF" root tbf rate "${SPEED_MBIT}mbit" burst 256kb latency 50ms; then
		log "speed limit ${SPEED_MBIT} Mbit/s set on $IF"
	else
		log "ERROR: tc failed on $IF"
		rc=1
	fi
fi

tx=$(cat "$SYS_NET/$IF/statistics/tx_bytes" 2>/dev/null) && isnum "$tx" || die "cannot read tx_bytes of $IF"
month=$(date -u +%Y-%m)
mkdir -p "$STATE_DIR" || die "cannot create $STATE_DIR"

s_month= s_total= s_last= extra=
status=ok
if [ ! -f "$state" ]; then
	status=missing
else
	read -r s_month s_total s_last extra <"$state"
	case $s_month in [0-9][0-9][0-9][0-9]-[0-9][0-9]) ;; *) status=corrupt ;; esac
	isnum "$s_total" && isnum "$s_last" && [ -z "$extra" ] || status=corrupt
fi

case $status in
missing)
	# Count everything sent since boot: may overcount, never undercounts.
	total=$tx
	log "no state file; starting $month at $total bytes (sent since boot)"
	;;
corrupt)
	# Usage is unknown, so assume the cap is reached; the next month resets it.
	mv -f "$state" "$state.corrupt"
	total=$limit
	log "ERROR: state file corrupt (kept as $state.corrupt); assuming the cap is reached for $month"
	;;
*)
	if [ "$s_month" != "$month" ]; then
		total=0
		log "new month $month; counter reset (previous $s_month: $s_total bytes)"
	else
		if [ "$tx" -ge "$s_last" ]; then
			delta=$((tx - s_last))
		else
			delta=$tx
			log "tx counter restarted (reboot); adding $delta bytes"
		fi
		total=$((s_total + delta))
	fi
	;;
esac

# sync first: an empty file after a power cut would count as corrupt and close the site.
printf '%s %s %s\n' "$month" "$total" "$tx" >"$state.tmp" && { sync "$state.tmp" 2>/dev/null || :; } && mv -f "$state.tmp" "$state" || die "cannot write $state"

if [ "$total" -ge "$limit" ]; then
	running=$(dc ps -q --status running caddy) || die "docker compose ps failed; cannot check caddy"
	if [ -n "$running" ]; then
		log "LIMIT REACHED: $total of $limit bytes sent in $month; stopping caddy (site offline until next month or a higher LIMIT_GB)"
		: >"$marker"
		dc stop caddy || die "docker compose stop caddy failed; will retry next run"
	fi
elif [ -f "$marker" ]; then
	log "$total bytes sent in $month, below the limit of $limit; starting caddy"
	dc start caddy && rm -f "$marker" || die "docker compose start caddy failed; will retry next run"
fi
exit $rc
