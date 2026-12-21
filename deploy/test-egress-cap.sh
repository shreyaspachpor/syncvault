#!/bin/sh
# Tests egress-cap.sh with stubbed docker, tc and date; touches nothing outside a temp dir.
# Run: sh deploy/test-egress-cap.sh
here=$(cd "$(dirname "$0")" && pwd)
T=$(mktemp -d) || exit 1
trap 'rm -rf "$T"' EXIT
mkdir -p "$T/bin" "$T/net/eth0/statistics" "$T/deploy"
S=$T/state/egress.state fails=0

cat >"$T/bin/docker" <<'X'
#!/bin/sh
echo "$*" >>"$T/docker.log"
for a; do case $a in ps | stop | start) v=$a ;; esac; done
case $v in
ps) if [ -f "$T/running" ]; then echo cid; fi ;;
stop) rm -f "$T/running" ;;
start) : >"$T/running" ;;
esac
X
cat >"$T/bin/tc" <<'X'
#!/bin/sh
case $2 in
show) cat "$T/tc.state" 2>/dev/null ;;
replace) echo "$*" >>"$T/tc.log"; echo "qdisc tbf 8001: root refcnt 2 rate 100Mbit burst 256Kb lat 50ms" >"$T/tc.state" ;;
esac
X
cat >"$T/bin/date" <<'X'
#!/bin/sh
cat "$T/month"
X
chmod +x "$T"/bin/*
export T
[ "$(PATH=$T/bin:$PATH command -v docker)" = "$T/bin/docker" ] || { echo "stubs are not used, stopping"; exit 1; }

tx() { echo "$1" >"$T/net/eth0/statistics/tx_bytes"; }
month() { echo "$1" >"$T/month"; }
run() {
	PATH=$T/bin:$PATH STATE_DIR=$T/state DEPLOY_DIR=$T/deploy SYS_NET=$T/net IFACE=eth0 sh "$here/egress-cap.sh" >"$T/out" 2>&1
	rc=$?
	sed 's/^/    /' "$T/out"
}
count() { grep -c "$1" "$2" 2>/dev/null || true; }
check() { # name, command
	if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fails=$((fails + 1)); fi
}

month 2026-12
echo "== growth is added"
tx 1000; run
check "first run starts at bytes since boot, logged" "grep -q 'no state file' $T/out && [ \"\$(cat $S)\" = '2026-12 1000 1000' ]"
tx 6000; run
check "growth added" "[ \"\$(cat $S)\" = '2026-12 6000 6000' ]"
check "quiet when nothing happens" "[ ! -s $T/out ]"
check "tc applied once" "[ \"\$(count replace $T/tc.log)\" = 1 ]"

echo "== reboot (counter restarts at 0)"
tx 500; run
check "adds bytes since boot" "[ \"\$(cat $S)\" = '2026-12 6500 500' ]"

echo "== cap stops caddy, once"
: >"$T/running"
tx 2000000500; export LIMIT_GB=1; run
check "caddy stopped" "[ \"\$(count ' stop ' $T/docker.log)\" = 1 ] && [ ! -f $T/running ]"
check "marker written, limit logged" "[ -f $T/state/caddy-stopped-by-cap ] && grep -q 'LIMIT REACHED' $T/out"
run
check "second run does nothing twice" "[ \"\$(count ' stop ' $T/docker.log)\" = 1 ] && [ ! -s $T/out ]"
: >"$T/running"; run
check "manual restart is stopped again" "[ \"\$(count ' stop ' $T/docker.log)\" = 2 ] && [ ! -f $T/running ]"

echo "== raising the limit restarts caddy"
export LIMIT_GB=100; run
check "caddy started, marker removed" "[ -f $T/running ] && [ ! -f $T/state/caddy-stopped-by-cap ]"

echo "== month change restarts only what the script stopped"
export LIMIT_GB=1; run
check "stopped again at cap" "[ ! -f $T/running ] && [ -f $T/state/caddy-stopped-by-cap ]"
month 2027-01; tx 2000000900; run
check "new month: counter reset, caddy started" "[ \"\$(cat $S)\" = '2027-01 0 2000000900' ] && [ -f $T/running ] && [ ! -f $T/state/caddy-stopped-by-cap ]"
rm -f "$T/running"; month 2027-02; run
starts=$(count ' start ' $T/docker.log)
check "stopped by owner, no marker: left alone" "[ ! -f $T/running ] && [ \"\$starts\" = \"\$(count ' start ' $T/docker.log)\" ]"

echo "== corrupt state"
export LIMIT_GB=80
echo "garbage" >"$S"; : >"$T/running"; run
check "logged, kept, treated as capped" "grep -q 'corrupt' $T/out && [ -f $S.corrupt ] && [ ! -f $T/running ] && [ -f $T/state/caddy-stopped-by-cap ]"

echo "== failures that must not close the site"
rm -f "$T/net/eth0/statistics/tx_bytes"; n=$(count ' stop ' $T/docker.log); run
check "no tx_bytes: error, no stop" "[ $rc != 0 ] && grep -q ERROR $T/out && [ \"\$(count ' stop ' $T/docker.log)\" = \"$n\" ]"
check "tc applied only once overall" "[ \"\$(count replace $T/tc.log)\" = 1 ]"

[ $fails = 0 ] && echo "ALL PASSED" || { echo "$fails FAILED"; exit 1; }
