#!/bin/bash
# Starts one agent's vPhone MCP server. Each agent uses its own directory.
#   scripts/start-mcp.sh --state-dir AGENT_DIR [--channel [--channel-trust VN,VN]]
# --channel lets Claude Code be woken by calls and notes (research preview).
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"
usage() { echo 'Usage: scripts/start-mcp.sh --state-dir /absolute/agent-directory [--channel [--channel-trust VN,VN]]'; }
[[ "${1:-}" != --help && "${1:-}" != -h ]] || { usage; exit 0; }
[[ $# -ge 2 && "$1" == --state-dir && "$2" = /* ]] || { usage >&2; exit 2; }
state_dir=$2
shift 2
channel=()
if [[ "${1:-}" == --channel ]]; then
  channel=(-channel)
  shift
  if [[ "${1:-}" == --channel-trust && -n "${2:-}" ]]; then
    channel+=(-channel-trust "$2")
    shift 2
  fi
fi
[[ $# == 0 ]] || { usage >&2; exit 2; }
[[ ! -L "$state_dir" ]] || { echo 'The agent directory must not be a symlink.' >&2; exit 1; }
umask 077
mkdir -p "$state_dir"
chmod 700 "$state_dir"
state_dir=$(cd "$state_dir" && pwd -P)
[[ "$state_dir" != *:* ]] || { echo 'The agent directory path cannot contain colons.' >&2; exit 2; }
cd "$kit"
exec docker compose run --rm --no-deps -T --user "$(id -u):$(id -g)" \
  --volume "$state_dir:/state" mcp \
  5xb-mcp -state-dir /state -client-state-dir "$state_dir" \
  -public-switch-url "http://127.0.0.1:${NUMBER_FIVE_PORT:-8087}" ${channel[@]+"${channel[@]}"}
