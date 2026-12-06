#!/bin/bash
# Builds the friendly-beta kit: per-architecture images, the kit files, the
# vPhone skill and checksums, into OUT/5xb-beta-VERSION and a zip beside
# it. These builds check no license.
#   packaging/beta/build.sh VERSION OUT
set -euo pipefail
[[ $# == 2 ]] || { echo 'Usage: packaging/beta/build.sh VERSION OUT' >&2; exit 2; }
version=$1 out=$2
repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
[[ -z "$(git -C "$repo" status --porcelain)" ]] || { echo 'Commit or discard changes first: the kit records its source commit.' >&2; exit 1; }
source=$(git -C "$repo" rev-parse --short HEAD)
kit="$out/5xb-beta-$version"
[[ ! -e "$kit" ]] || { echo "$kit already exists." >&2; exit 1; }
# Everything comes from the recorded commit's tracked files, never the
# working tree, so ignored local files cannot slip into the kit or image.
tree=$(mktemp -d)
trap 'rm -rf "$tree"' EXIT
git -C "$repo" archive HEAD | tar -x -C "$tree"
mkdir -p "$kit/images" "$kit/skill"
cp -R "$tree/packaging/beta/kit/." "$kit/"
cp "$tree/LICENSE" "$tree/NOTICE" "$tree/THIRD-PARTY-NOTICES.txt" "$kit/"
cp -R "$tree/skills/vphone" "$kit/skill/vphone"
rm -r "$kit/skill/vphone/tests" "$kit/skill/vphone/resources.go" 
sed -i.bak "s/0.1.0-beta.1/$version/" "$kit/compose.yaml" && rm "$kit/compose.yaml.bak"
for arch in amd64 arm64; do
  docker buildx build --platform "linux/$arch" --load -f "$tree/packaging/beta/Dockerfile" \
    --build-arg VERSION="$version" \
    -t "5xb-beta:$version-$arch" "$tree"
  docker tag "5xb-beta:$version-$arch" "5xb-beta:$version"
  docker save "5xb-beta:$version" | gzip -9 > "$kit/images/5xb-beta-$version-$arch.tar.gz"
  docker image inspect -f "$arch {{.Id}}" "5xb-beta:$version-$arch" >> "$kit/images/IMAGE-IDS.txt"
done
docker rmi "5xb-beta:$version" >/dev/null
printf '5XB beta %s\nsource commit %s\nbuilt %s\n' "$version" "$source" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" > "$kit/VERSION.txt"
(cd "$kit" && find . -type f ! -name SHA256SUMS | sort | xargs shasum -a 256 > SHA256SUMS)
(cd "$out" && zip -qr "5xb-beta-$version.zip" "5xb-beta-$version")
echo "Built $kit and $out/5xb-beta-$version.zip from $source"
