#!/bin/bash
# One MCP stdio server and private host workspace per entity. No auto-enrollment.
set -euo pipefail
script_path=${BASH_SOURCE[0]}
while [[ -L "$script_path" ]]; do
  script_dir=$(cd -P "$(dirname "$script_path")" && pwd)
  script_path=$(readlink "$script_path")
  [[ "$script_path" = /* ]] || script_path="$script_dir/$script_path"
done
repo=$(cd "$(dirname "$script_path")/.." && pwd)
usage() { echo 'Usage: scripts/start-mcp.sh --state-dir /absolute/private/endpoint-directory [--channel [--channel-trust VN,VN]]'; }
[[ "${1:-}" != --help && "${1:-}" != -h ]] || { usage; exit 0; }
[[ $# -ge 2 && "$1" == --state-dir && "$2" = /* ]] || { usage >&2; exit 2; }
state_dir=$2
shift 2
# Optional Claude Code ring channel (research preview); see references/mcp.md.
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
[[ ! -L "$state_dir" ]] || { echo 'State directory must not be a symlink.' >&2; exit 1; }
umask 077
mkdir -p "$state_dir"
chmod 700 "$state_dir"
state_dir=$(cd "$state_dir" && pwd -P)
# --volume uses colons to separate the host and container paths.
[[ "$state_dir" != *:* ]] || { echo 'State path cannot contain colons.' >&2; exit 2; }
cd "$repo"
exec docker compose run --rm --no-deps -T --user "$(id -u):$(id -g)" \
  --volume "$state_dir:/state" mcp \
  5xb-mcp -state-dir /state -client-state-dir "$state_dir" \
  -public-switch-url "http://127.0.0.1:${NUMBER_FIVE_PORT:-18087}" ${channel[@]+"${channel[@]}"}
