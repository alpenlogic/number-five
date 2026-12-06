#!/bin/bash
# Builds the native Homebrew beta for the public tap alpenlogic/number-five:
#   OUT/5xb-homebrew-VERSION/release  per-platform archives of the switch
#                                         and its tools, and SHA256SUMS,
#                                         for the tap's GitHub release vVERSION
#   OUT/5xb-homebrew-VERSION/tap      Formula/number-five.rb, README.md and
#                                         START-HERE.md, the contents of the
#                                         tap repository
# Building publishes nothing. These builds check no license.
#   packaging/homebrew/build.sh VERSION OUT
set -euo pipefail
[[ $# == 2 ]] || { echo 'Usage: packaging/homebrew/build.sh VERSION OUT' >&2; exit 2; }
version=$1 out=$2
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] || { echo "Version $version is not like 0.1.0-beta.2." >&2; exit 2; }
repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
[[ -z "$(git -C "$repo" status --porcelain)" ]] || { echo 'Commit or discard changes first: the archives record their source commit.' >&2; exit 1; }
source=$(git -C "$repo" rev-parse --short HEAD)
kit="$out/5xb-homebrew-$version"
[[ ! -e "$kit" ]] || { echo "$kit already exists." >&2; exit 1; }
# Everything comes from the recorded commit's tracked files, never the
# working tree, so ignored local files cannot slip into an archive.
tree=$(mktemp -d)
trap 'rm -rf "$tree"' EXIT
git -C "$repo" archive HEAD | tar -x -C "$tree"
built=$(date -u +%Y-%m-%dT%H:%M:%SZ)
mkdir -p "$kit/release" "$kit/tap/Formula"
formula=$(cat "$tree/packaging/homebrew/number-five.rb.in")
formula=${formula//@RELEASE@/https://github.com/alpenlogic/homebrew-number-five/releases/download/v$version}
formula=${formula//@VERSION@/$version}
for platform in darwin-arm64 darwin-amd64 linux-arm64 linux-amd64; do
  os=${platform%-*} arch=${platform#*-}
  stage="$tree/stage/number-five-$version"
  rm -rf "$tree/stage"
  mkdir -p "$stage/bin" "$stage/tools"
  (cd "$tree" &&
    export CGO_ENABLED=0 GOOS=$os GOARCH=$arch GOFLAGS=-trimpath &&
    for cmd in 5xb 5xb-mcp 5xb-codex 5xb-claude 5xb-start 5xb-wait 5xb-vn-assign 5xb-vn-unassign 5xb-vn-list 5xb-vn-trust 5xb-vn-release 5xb-vn-hook 5xb-account 5xb-admin 5xb-cdr 5xb-migrate; do go build -ldflags "-s -w" -o "$stage/bin/$cmd" "./cmd/5xb${cmd#5xb}"; done &&
    go build -tags codexruntime -ldflags "-s -w" -o "$stage/bin/5xb-mcp-codex" ./cmd/5xb-mcp)
  cp "$tree"/packaging/beta/kit/tools/* "$stage/tools/"
  chmod 755 "$stage"/tools/* "$stage"/bin/*
  cp "$tree/LICENSE" "$tree/NOTICE" "$tree/THIRD-PARTY-NOTICES.txt" "$tree/packaging/homebrew/README.md" "$tree/packaging/homebrew/START-HERE.md" "$tree/packaging/homebrew/PROMPTS.md" "$tree/packaging/homebrew/5xb.json" "$stage/"
  cp -R "$tree/skills/vphone" "$stage/skill"
  rm -r "$stage/skill/tests" "$stage/skill/resources.go"
  printf '5XB %s, %s\nprofile: developer build (private switch; keeps call transcripts and notes locally)\nsource commit %s\nbuilt %s\n' "$version" "$platform" "$source" "$built" > "$stage/VERSION.txt"
  archive="$kit/release/number-five-$version-$platform.tar.gz"
  # Root ownership and no extended attributes, so the archive records no
  # local user or macOS metadata (which GNU tar warns about).
  if tar --version 2>/dev/null | grep -q bsdtar; then owner=(--uid 0 --gid 0 --uname root --gname root --no-xattrs --no-mac-metadata); else owner=(--owner=0 --group=0 --numeric-owner --no-xattrs); fi
  COPYFILE_DISABLE=1 tar "${owner[@]}" -C "$tree/stage" -czf "$archive" "number-five-$version"
  sum=$(shasum -a 256 "$archive" | cut -d' ' -f1)
  placeholder="@SHA_${os}_${arch}@"
  formula=${formula//"$placeholder"/$sum}
done
printf '%s\n' "$formula" > "$kit/tap/Formula/number-five.rb"
# One human walkthrough serves the tap front page and the installed guide.
cp "$tree/packaging/homebrew/README.md" "$kit/tap/README.md"
cp "$tree/packaging/homebrew/START-HERE.md" "$tree/LICENSE" "$tree/NOTICE" "$kit/tap/"
(cd "$kit/release" && shasum -a 256 number-five-*.tar.gz > SHA256SUMS)
echo "Built $kit from $source: tap/ for alpenlogic/homebrew-number-five, release/ for its release v$version"
