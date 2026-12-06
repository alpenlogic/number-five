#!/bin/bash
# Start only the switch in the current terminal.
set -euo pipefail
# Resolve links before locating the repository so a PATH entry works anywhere.
script_path=${BASH_SOURCE[0]}
while [[ -L "$script_path" ]]; do
  script_dir=$(cd -P "$(dirname "$script_path")" && pwd)
  script_path=$(readlink "$script_path")
  [[ "$script_path" = /* ]] || script_path="$script_dir/$script_path"
done
cd "$(dirname "$script_path")/.."

usage() {
  echo 'Usage: 5xb [--verbose|--quiet] (or bash scripts/start-5xb.sh)'
  echo '  --verbose  Show committed call events and messages (default).'
  echo '  --quiet    Show startup/errors only; JSONL transcripts are still recorded.'
}
if [[ "${1:-}" == '-h' || "${1:-}" == '--help' ]]; then usage; exit 0; fi
[[ $# -le 1 ]] || { usage >&2; exit 2; }
verbose=true
config=configs/5xb.json
for arg in "$@"; do
  case "$arg" in
    --verbose) verbose=true ;;
    --quiet) verbose=false ;;
    *) usage >&2; exit 2 ;;
  esac
done
[[ -x bin/5xb ]] || { echo 'Switch executable missing; run make build first.' >&2; exit 1; }

switch_url=http://127.0.0.1:8087
umask 077
mkdir -p run logs
if curl --connect-timeout 1 --max-time 2 -fsS "$switch_url/healthz" >/dev/null 2>&1; then
  echo 'A switch is already running on port 8087. Stop it before starting a new session.' >&2
  exit 1
fi
lock=run/terminal-switch.lock
if ! mkdir "$lock" 2>/dev/null; then
  echo 'The switch startup helper is already running.' >&2
  echo 'If it was force-killed, confirm it has stopped, then remove run/terminal-switch.lock.' >&2
  exit 1
fi
switch_pid=''
cleanup() {
  if [[ -n "$switch_pid" ]]; then
    kill -TERM "$switch_pid" 2>/dev/null || true
    wait "$switch_pid" 2>/dev/null || true
  fi
  rmdir "$lock"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

echo "Starting 5XB at $switch_url"
if [[ "$verbose" == true ]]; then
  echo 'Traffic display: on (call events, VN direction, sequence numbers and message text).'
else
  echo 'Traffic display: off; the complete transcript is still recorded in logs/.'
fi
echo 'Once it says listening: create an account once, if you have none,'
echo '  bin/5xb-account create -dir run/account'
echo 'then enroll a number for each agent: bin/5xb-account enroll (see README.md).'
echo 'Keep this window open. Ctrl-C stops the switch.'
bin/5xb -config "$config" -verbose="$verbose" &
switch_pid=$!
wait "$switch_pid"
switch_pid=''
