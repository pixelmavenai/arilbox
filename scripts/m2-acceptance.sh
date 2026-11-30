#!/bin/bash
# M2 acceptance (SPEC §19): create a Debian 13 container via the API, check it
# gets an IP and reaches the internet, then delete it and check for leftovers.
#
# Runs the real daemon with packaging/dev-config.toml, so it uses the real
# bridge arilbox0 (10.88.0.1/24), nftables table ip arilbox and tank/arilbox.
# The container is named arilbox-test-it-demo. Usage, from the repo root:
#
#   go build -o .dev/arilboxd ./cmd/arilboxd   # as your user, not root
#   sudo scripts/m2-acceptance.sh
#
# Since M3 the API needs a session: the script logs in as ARILBOX_USER
# (default admin) and asks for the password (or reads ARILBOX_PASSWORD).
# Finish first-run setup in the browser before running it.
#
# Set ARILBOXD to use a binary somewhere else.
set -euo pipefail

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
BIN=${ARILBOXD:-$REPO/.dev/arilboxd}
LOG=$REPO/.dev/m2-daemon.log
NAME=arilbox-test-it-demo
API=https://127.0.0.1:8443/api/v1

[ "$(id -u)" = 0 ] || { echo "run as root (sudo)"; exit 1; }
[ -x "$BIN" ] || { echo "missing $BIN: run 'go build -o .dev/arilboxd ./cmd/arilboxd' as your user first"; exit 1; }

ARILBOX_USER=${ARILBOX_USER:-admin}
if [ -z "${ARILBOX_PASSWORD:-}" ]; then
  read -rsp "Arilbox password for $ARILBOX_USER: " ARILBOX_PASSWORD; echo
fi
export ARILBOX_USER ARILBOX_PASSWORD
JAR=$(mktemp)
c() { curl -sk --max-time 30 -b "$JAR" -c "$JAR" "$@"; }
jget() { python3 -I -c 'import json,sys; d=json.load(sys.stdin); print(eval("d"+sys.argv[1]))' "$1"; }
wait_job() {
  local id=$1 status
  for _ in $(seq 1 900); do
    status=$(c "$API/jobs/$id" | jget '["status"]')
    case $status in succeeded|failed|cancelled) break ;; esac
    sleep 1
  done
  echo "job $id: $status"
  [ "$status" = succeeded ] || { c "$API/jobs/$id"; echo; return 1; }
}

cd "$REPO"
"$BIN" --config packaging/dev-config.toml >"$LOG" 2>&1 &
DPID=$!
trap 'rm -f "$JAR"; kill -TERM $DPID 2>/dev/null; wait $DPID 2>/dev/null || true; echo "--- daemon log (last 25 lines)"; tail -25 "$LOG"' EXIT
for _ in $(seq 1 50); do c -o /dev/null "$API/health" && break; sleep 0.2; done

echo "--- login as $ARILBOX_USER"
# The password goes through stdin, never the command line.
python3 -I -c 'import json,os; print(json.dumps({"username": os.environ["ARILBOX_USER"], "password": os.environ["ARILBOX_PASSWORD"]}))' |
  c -X POST -H 'X-Arilbox-Request: 1' -H 'Content-Type: application/json' --data-binary @- "$API/auth/login" -o /dev/null -w '%{http_code}\n' |
  grep -qx 200 || { echo "login failed (finish setup in the browser, check the password)"; exit 1; }

echo "--- capabilities"; c "$API/host/capabilities"; echo
echo "--- bridge + nft";   ip -br addr show arilbox0; nft list table ip arilbox | grep masquerade

echo "--- create (first run downloads debian/13)"
JOB=$(c -X POST -H 'X-Arilbox-Request: 1' -d "{\"name\":\"$NAME\",\"limits\":{\"cores\":1,\"memory_mb\":512}}" "$API/containers" | jget '["job_id"]')
wait_job "$JOB"

echo "--- start"
JOB=$(c -X POST -H 'X-Arilbox-Request: 1' "$API/containers/$NAME/start" | jget '["job_id"]')
wait_job "$JOB"

echo "--- container"; c "$API/containers/$NAME"; echo
echo "--- inside: uid_map, DNS, internet"
lxc-attach -n "$NAME" -- cat /proc/self/uid_map
lxc-attach -n "$NAME" -- getent hosts deb.debian.org
lxc-attach -n "$NAME" -- timeout 120 apt-get update -q | tail -3

echo "--- job events (SSE replay of the start job)"
c --max-time 10 "$API/jobs/$JOB/events" | head -20

echo "--- delete (force)"
JOB=$(c -X DELETE -H 'X-Arilbox-Request: 1' "$API/containers/$NAME?force=true" | jget '["job_id"]')
wait_job "$JOB"
echo "--- leftovers (should be empty)"
lxc-ls -1 | grep -x "$NAME" || true
zfs list -H -o name -r tank/arilbox/containers | grep "$NAME" || true
echo "M2 ACCEPTANCE OK"
