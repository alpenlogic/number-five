#!/bin/bash
# Moves a Docker switch's data to its Number Five volume, once, with the
# switch stopped. It copies the old Compose project's data volume (vswitch-dev
# or vswitch) to the new project's (5xb-dev or 5xb), checks the copy file by
# file, and only then marks the old volume MOVED-TO-5XB. The old volume stays
# as a backup; nothing is deleted.
#   scripts/5xb-docker-migrate.sh          show what it would do
#   scripts/5xb-docker-migrate.sh -apply   migrate
#   scripts/5xb-docker-migrate.sh -check   exit 3 while a migration is pending
# The same script is in the source tree and the kit; it works out the
# project names from the compose.yaml beside its scripts folder.
set -euo pipefail
script_path=${BASH_SOURCE[0]}
while [[ -L "$script_path" ]]; do
  script_dir=$(cd -P "$(dirname "$script_path")" && pwd)
  script_path=$(readlink "$script_path")
  [[ "$script_path" = /* ]] || script_path="$script_dir/$script_path"
done
dir=$(cd "$(dirname "$script_path")/.." && pwd)
usage() { echo 'Usage: scripts/5xb-docker-migrate.sh [-apply|-check]'; }
# copy_body copies OLD into NEW (stamped first), leaving out locks, sockets
# and PID files, and fails unless every file's SHA-256 matches. Every stage
# of every pipeline must succeed. It runs in the switch image; "__copy OLD
# NEW STAMP" runs it here, for tests.
copy_body='
set -euo pipefail
old=$1 new=$2
printf "%s\n" "$3" > "$new/.5xb-migration"
tar -C "$old" --exclude="*.lock" --exclude="*.sock" --exclude="*.pid" -cf - . | tar -C "$new" -xpf -
sums() {
  (cd "$1" && find . -type f ! -name "*.lock" ! -name "*.sock" ! -name "*.pid" ! -name .5xb-migration ! -name MOVED-TO-5XB -print0 |
    xargs -0 -r sha256sum | LC_ALL=C sort -k2)
}
a=$(sums "$old")
b=$(sums "$new")
[[ "$a" == "$b" ]] || { echo "The copy differs from the original." >&2; exit 1; }
'
if [[ "${1:-}" == __copy && $# == 4 ]]; then
  exec bash -c "$copy_body" copy "$2" "$3" "$4"
fi
mode=report
case "${1:-}" in
  '') ;;
  -apply) mode=apply ;;
  -check) mode=check ;;
  -h|--help) usage; exit 0 ;;
  *) usage >&2; exit 2 ;;
esac
[[ $# -le 1 ]] || { usage >&2; exit 2; }

new=$(sed -n 's/^name: *//p' "$dir/compose.yaml" | head -1)
[[ "$new" == 5xb* ]] || { echo "Cannot tell the Compose project from $dir/compose.yaml." >&2; exit 1; }
old=vswitch${new#5xb}
src=${old}_switch-data
dst=${new}_switch-data
say() { [[ $mode == check ]] || echo "$@"; }
volume() { docker volume inspect "$1" >/dev/null 2>&1; }

if ! volume "$src"; then
  say "No $src volume: nothing to migrate."
  exit 0
fi
image=$(cd "$dir" && docker compose config --images 2>/dev/null | head -1)
if [[ -z "$image" ]] || ! docker image inspect "$image" >/dev/null 2>&1; then
  echo "The switch image ${image:-for $dir} is not in Docker; build or load it first." >&2
  exit 1
fi
# Runs a command in the switch image as the switch's user, with no network.
in_image() { docker run --rm --network none --user 10001:10001 "$@"; }

# Complete: the old volume's marker is the new volume's stamp.
if in_image -v "$src:/old:ro" "$image" test -e /old/MOVED-TO-5XB; then
  if volume "$dst" && in_image -v "$src:/old:ro" -v "$dst:/data:ro" "$image" cmp -s /old/MOVED-TO-5XB /data/.5xb-migration; then
    say "$src was already moved to $dst."
    exit 0
  fi
  echo "$src is marked as moved, but $dst is missing or was not made by that migration; nothing will start until someone looks." >&2
  exit 3
fi
if [[ $mode == check ]]; then
  echo "This switch's data is still in the Docker volume $src: stop the switch, then run scripts/5xb-docker-migrate.sh." >&2
  exit 3
fi

refuse=()
for project in "$old" "$new"; do
  if [[ -n "$(docker ps -q --filter "label=com.docker.compose.project=$project")" ]]; then
    refuse+=("the $project Compose project is running: docker compose -p $project stop")
  fi
done
if volume "$dst"; then
  refuse+=("$dst already exists but the migration did not complete. If it holds nothing you need (docker compose up made it before migrating, or an earlier run stopped), remove it with: docker volume rm $dst")
fi
if (( ${#refuse[@]} > 0 )); then
  echo 'Nothing was changed:' >&2
  printf '  - %s\n' "${refuse[@]}" >&2
  exit 1
fi
if [[ $mode == report ]]; then
  echo "Would copy the Docker volume $src to $dst, check it, and keep $src as a backup."
  echo 'Run scripts/5xb-docker-migrate.sh -apply to migrate.'
  exit 0
fi

stamp="5xb-migrate $(date -u +%Y%m%dT%H%M%SZ) from $src"
docker volume create --label "com.docker.compose.project=$new" --label com.docker.compose.volume=switch-data "$dst" >/dev/null
# The new volume is mounted at /data, so Docker gives it the image's
# ownership of that folder.
in_image -v "$src:/old:ro" -v "$dst:/data" "$image" bash -c "$copy_body" copy /old /data "$stamp" ||
  { echo "Copying failed; $src is unchanged. Remove $dst (docker volume rm $dst) and run this again." >&2; exit 1; }
in_image -v "$src:/old" -v "$dst:/data:ro" "$image" cp /data/.5xb-migration /old/MOVED-TO-5XB
echo "Copied $src to $dst and kept $src as a backup (marked MOVED-TO-5XB)."
echo 'Start the switch as before: docker compose up -d'
