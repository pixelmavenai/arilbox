#!/bin/bash
# v1.0 acceptance (SPEC §19): fresh Debian 13 → install .deb → working platform.
# Run it on the fresh test machine (not the dev machine), as root, after:
#   1. sudo apt install ./arilbox_<version>_amd64.deb
#   2. a ZFS pool and the [[storage]] block in /etc/arilbox/config.toml, then
#      sudo systemctl restart arilboxd (docs/install.md steps 2 and 4)
#   3. the admin account, created in the browser from the setup link
#
# Stages, in order:
#   sudo ./v1-acceptance.sh check          service, storage, a container with internet
#   sudo reboot
#   sudo ./v1-acceptance.sh after-reboot   the container came back by itself
#   sudo ./v1-acceptance.sh cleanup        delete the container
#
# It logs in as ARILBOX_USER (default admin) and asks for the password (or
# reads ARILBOX_PASSWORD). Only the container "acceptance-demo" is created.
set -euo pipefail

STAGE=${1:-check}
NAME=acceptance-demo
API=https://127.0.0.1:8443/api/v1

[ "$(id -u)" = 0 ] || { echo "run as root (sudo)"; exit 1; }
ok() { echo "  ok: $*"; }
fail() { echo "  FAIL: $*"; exit 1; }

ARILBOX_USER=${ARILBOX_USER:-admin}
if [ -z "${ARILBOX_PASSWORD:-}" ]; then
  read -rsp "Arilbox password for $ARILBOX_USER: " ARILBOX_PASSWORD; echo
fi
export ARILBOX_USER ARILBOX_PASSWORD
JAR=$(mktemp)
trap 'rm -f "$JAR"' EXIT
c() { curl -sk --max-time 30 -b "$JAR" -c "$JAR" "$@"; }
jget() { python3 -I -c 'import json,sys; d=json.load(sys.stdin); print(eval("d"+sys.argv[1]))' "$1"; }
post() { c -X POST -H 'X-Arilbox-Request: 1' -H 'Content-Type: application/json' "$@"; }
wait_job() {
  local id=$1 status=""
  for _ in $(seq 1 900); do
    status=$(c "$API/jobs/$id" | jget '["status"]')
    case $status in succeeded | failed | cancelled) break ;; esac
    sleep 1
  done
  [ "$status" = succeeded ] || { c "$API/jobs/$id"; echo; fail "job $id: $status"; }
}
state() { c "$API/containers/$NAME" | jget '["state"]'; }

echo "--- service"
systemctl is-active --quiet arilboxd || fail "arilboxd is not active"
ok "arilboxd active ($(dpkg-query -W -f '${Version}' arilbox))"
[ "$(systemctl show -p Type --value arilboxd)" = notify ] || fail "unit is not Type=notify"
[ "$(systemctl is-enabled arilboxd)" = enabled ] || fail "arilboxd is not enabled"
ok "Type=notify, enabled"
c -o /dev/null -w '%{http_code}' "$API/health" | grep -qx 200 || fail "health check"
ok "health"

echo "--- login as $ARILBOX_USER"
# The password goes through stdin, never the command line.
python3 -I -c 'import json,os; print(json.dumps({"username": os.environ["ARILBOX_USER"], "password": os.environ["ARILBOX_PASSWORD"]}))' |
  post --data-binary @- "$API/auth/login" -o /dev/null -w '%{http_code}\n' |
  grep -qx 200 || fail "login (finish setup in the browser, check the password)"
ok "logged in"

case $STAGE in
check)
  echo "--- files and host"
  [ "$(stat -c %a /etc/arilbox)" = 750 ] || fail "/etc/arilbox is not 0750"
  [ -s /etc/arilbox/tls/cert.pem ] && [ "$(stat -c %a /etc/arilbox/tls/key.pem)" = 600 ] || fail "TLS cert/key"
  ok "/etc/arilbox 0750, TLS certificate generated, key 0600"
  grep -q '^root:100000:65536$' /etc/subuid && grep -q '^root:100000:65536$' /etc/subgid || fail "root subordinate IDs"
  ok "root has subordinate IDs 100000-165535"
  c "$API/host/capabilities"; echo
  pools=$(c "$API/storage")
  echo "  storage: $pools"
  python3 -I -c 'import json,sys; p=json.load(sys.stdin)["pools"]; sys.exit(0 if p and all(x["available"] for x in p) else 1)' <<<"$pools" ||
    fail "no available storage pool (configure [[storage]], restart arilboxd)"
  ok "storage available"
  ip -br addr show arilbox0 | grep -q 10.88.0.1 || fail "bridge arilbox0"
  nft list table ip arilbox | grep -q masquerade || fail "nftables NAT"
  pgrep -af 'dnsmasq.*--interface=arilbox0' >/dev/null || fail "dnsmasq for arilbox0"
  ok "bridge, NAT, dnsmasq"

  echo "--- container $NAME (first run downloads debian/13)"
  if c -o /dev/null -w '%{http_code}' "$API/containers/$NAME" | grep -qx 200; then
    fail "$NAME exists already; run '$0 cleanup' first"
  fi
  job=$(post -d "{\"name\":\"$NAME\",\"autostart\":true,\"limits\":{\"cores\":1,\"memory_mb\":512}}" "$API/containers" | jget '["job_id"]')
  wait_job "$job"
  job=$(post "$API/containers/$NAME/start" | jget '["job_id"]')
  wait_job "$job"
  ip4=""
  for _ in $(seq 1 60); do
    ip4=$(c "$API/containers/$NAME" | jget '["ipv4"][0] if d["ipv4"] else ""')
    [ -n "$ip4" ] && break
    sleep 1
  done
  [ -n "$ip4" ] || fail "no IPv4 address"
  ok "running with IPv4 $ip4"
  grep -q '^lxc.start.auto = 0$' "/var/lib/lxc/$NAME/config" || fail "LXC autostart is not off"
  lxc-attach -n "$NAME" -- getent hosts deb.debian.org >/dev/null || fail "DNS inside"
  lxc-attach -n "$NAME" -- timeout 120 apt-get update -q >/dev/null || fail "internet inside"
  ok "DNS and internet inside"
  echo "--- restart the service: the container keeps running"
  systemctl restart arilboxd
  [ "$(state)" = running ] || fail "container stopped with the service"
  ok "still running"
  echo
  echo "CHECK OK. Now install an app in the browser (e.g. Open WebUI), then:"
  echo "  sudo reboot,  then:  sudo $0 after-reboot"
  ;;
after-reboot)
  echo "--- after reboot"
  s=""
  for _ in $(seq 1 120); do
    s=$(state)
    [ "$s" = running ] && break
    sleep 1
  done
  [ "$s" = running ] || fail "$NAME is $s after the reboot"
  ok "$NAME was started by arilboxd"
  journalctl -b -u arilboxd -g 'autostart after host boot' --no-pager -o cat | tail -1
  c "$API/apps"; echo
  echo
  echo "AFTER-REBOOT OK. Check that the app is healthy in the browser, then: sudo $0 cleanup"
  ;;
cleanup)
  job=$(c -X DELETE -H 'X-Arilbox-Request: 1' "$API/containers/$NAME?force=true" | jget '["job_id"]')
  wait_job "$job"
  ok "deleted $NAME"
  ;;
*)
  echo "usage: $0 check|after-reboot|cleanup"
  exit 2
  ;;
esac
