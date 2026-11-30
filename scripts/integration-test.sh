#!/bin/bash
# Runs the LXC/ZFS integration tests as root (CLAUDE.md "Test safety rules").
# Usage, from anywhere:   scripts/integration-test.sh [go test args, e.g. -run TestX]
# It re-runs itself with sudo, keeps your PATH (so `go` is found) and uses
# root's own Go build cache, so no root-owned files end up in yours.
# Output is filtered to test results and test messages; set VERBOSE=1 for
# the daemon and job logs too.
set -euo pipefail

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
if [ "$(id -u)" != 0 ]; then
  exec sudo -E env "PATH=$PATH" VERBOSE="${VERBOSE:-}" "$0" "$@"
fi
cd "$REPO"
export GOCACHE=/root/.cache/go-build

if [ -n "${VERBOSE:-}" ]; then
  exec go test -tags lxc_integration -p 1 -count=1 -v "$@" ./tests/
fi
# Keep results and the tests' own messages; drop log lines from the
# components (slog writer) and job progress.
go test -tags lxc_integration -p 1 -count=1 -v "$@" ./tests/ 2>&1 |
  grep -E "^(=== RUN|--- |FAIL|ok|PASS)|_test\.go:[0-9]+: |^        " |
  grep -vE "level=(INFO|DEBUG)|\[job [a-z_]+\] "
