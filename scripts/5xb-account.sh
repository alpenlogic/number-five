#!/bin/bash
# Account holder's management command for the Docker switch. It runs
# 5xb-account inside the switch's network namespace, where account
# management is loopback. Details are read from stdin, never arguments.
#   scripts/5xb-account.sh create /absolute/private/account-dir < details.json
#   scripts/5xb-account.sh enroll /absolute/private/account-dir /absolute/private/endpoint-dir [name]
# A switch deployed under another Compose project (for example one
# with an override file) needs the same Compose settings:
#   COMPOSE_PROJECT_NAME=my-other-switch \
#   COMPOSE_FILE=compose.yaml:compose.override.yaml scripts/5xb-account.sh ...
set -euo pipefail
script_path=${BASH_SOURCE[0]}
while [[ -L "$script_path" ]]; do
  script_dir=$(cd -P "$(dirname "$script_path")" && pwd)
  script_path=$(readlink "$script_path")
  [[ "$script_path" = /* ]] || script_path="$script_dir/$script_path"
done
repo=$(cd "$(dirname "$script_path")/.." && pwd)
usage() {
  echo 'Usage: scripts/5xb-account.sh create ACCOUNT_DIR | enroll ACCOUNT_DIR ENDPOINT_DIR [NAME]  (absolute paths)'
  echo 'Set COMPOSE_PROJECT_NAME/COMPOSE_FILE to match a switch deployed under another Compose project.'
}
# Fail early, before Compose creates anything, if the switch container for
# this project is not running: it must share that container's network.
running_switch() {
  # The default project's data may still be in its vSwitch volume.
  if [[ -z "${COMPOSE_PROJECT_NAME:-}" ]]; then
    "$repo/scripts/5xb-docker-migrate.sh" -check || exit 1
  fi
  [[ -n "$(docker compose ps -q --status running 5xb 2>/dev/null)" ]] || {
    echo 'No running 5xb container for this Compose project; check COMPOSE_PROJECT_NAME/COMPOSE_FILE.' >&2
    exit 1
  }
}
# The command runs in a container; show host paths instead of its mounts.
# Bash substitution with a quoted replacement is literal, so paths with &, #
# or backslashes print as given.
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
command=${1:-}
case "$command" in
  create)
    [[ $# == 2 ]] || { usage >&2; exit 2; }
    account=$(private_dir "$2")
    cd "$repo"
    running_switch
    # Interactive prompts need the terminal, so the account path is shown here.
    docker compose run --rm --no-deps --user "$(id -u):$(id -g)" \
      --volume "$account:/account" mcp 5xb-account create -dir /account
    echo "Account directory on this host: $account"
    ;;
  enroll)
    [[ $# == 3 || $# == 4 ]] || { usage >&2; exit 2; }
    account=$(private_dir "$2")
    endpoint=$(private_dir "$3")
    cd "$repo"
    running_switch
    docker compose run --rm --no-deps -T --user "$(id -u):$(id -g)" \
      --volume "$account:/account" --volume "$endpoint:/state" mcp \
      5xb-account enroll -dir /account -state-dir /state -name "${4:-}" \
      -public-switch-url "http://127.0.0.1:${NUMBER_FIVE_PORT:-18087}" | hostpaths
    ;;
  *) usage >&2; exit 2 ;;
esac
