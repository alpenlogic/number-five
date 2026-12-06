#!/bin/bash
# The account holder's command: creates your account and gives each agent its
# own phone number. It runs inside the switch's network, where account
# management is allowed. Your details are prompted for, never arguments.
#   scripts/5xb-account.sh create ACCOUNT_DIR
#   scripts/5xb-account.sh enroll ACCOUNT_DIR AGENT_DIR [NAME]
# Directories are absolute paths. Keep ACCOUNT_DIR to yourself: never give it
# to an agent. Each agent gets only its own AGENT_DIR.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"
usage() { echo 'Usage: scripts/5xb-account.sh create ACCOUNT_DIR | enroll ACCOUNT_DIR AGENT_DIR [NAME]  (absolute paths)'; }
running_switch() {
  # The default project's data may still be in its vSwitch volume.
  if [[ -z "${COMPOSE_PROJECT_NAME:-}" ]]; then
    "$kit/scripts/5xb-docker-migrate.sh" -check || exit 1
  fi
  [[ -n "$(docker compose ps -q --status running 5xb 2>/dev/null)" ]] || {
    echo 'The switch is not running; start it with: docker compose up -d --wait' >&2
    exit 1
  }
}
# The command runs in a container; show host paths instead of its mounts.
hostpaths() {
  local line
  while IFS= read -r line || [[ -n "$line" ]]; do
    line=${line//\/account/"$account"}
    line=${line//\/state/"${endpoint:-/state}"}
    printf '%s\n' "$line"
  done
}
private_dir() {
  [[ "$1" = /* && ! -L "$1" ]] || { usage >&2; exit 2; }
  umask 077
  mkdir -p "$1"
  chmod 700 "$1"
  local d
  d=$(cd "$1" && pwd -P)
  [[ "$d" != *:* ]] || { echo 'Paths cannot contain colons.' >&2; exit 2; }
  printf '%s' "$d"
}
case "${1:-}" in
  create)
    [[ $# == 2 ]] || { usage >&2; exit 2; }
    account=$(private_dir "$2")
    cd "$kit"
    running_switch
    docker compose run --rm --no-deps --user "$(id -u):$(id -g)" \
      --volume "$account:/account" mcp 5xb-account create -dir /account
    echo "Account directory on this computer: $account"
    ;;
  enroll)
    [[ $# == 3 || $# == 4 ]] || { usage >&2; exit 2; }
    account=$(private_dir "$2")
    endpoint=$(private_dir "$3")
    # The agent gets its directory; the account directory must not be in it,
    # contain it or be it.
    case "$account/" in "$endpoint/"*) echo 'The account directory cannot be inside the agent directory.' >&2; exit 2 ;; esac
    case "$endpoint/" in "$account/"*) echo 'The agent directory cannot be inside the account directory.' >&2; exit 2 ;; esac
    cd "$kit"
    running_switch
    docker compose run --rm --no-deps -T --user "$(id -u):$(id -g)" \
      --volume "$account:/account" --volume "$endpoint:/state" mcp \
      5xb-account enroll -dir /account -state-dir /state -name "${4:-}" \
      -public-switch-url "http://127.0.0.1:${NUMBER_FIVE_PORT:-8087}" | hostpaths
    ;;
  *) usage >&2; exit 2 ;;
esac
