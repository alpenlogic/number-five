#!/bin/bash
# Loads the 5XB image for this computer's processor into Docker.
#   scripts/load-image.sh
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"
case "$(docker version --format '{{.Server.Arch}}')" in
  arm64|aarch64) arch=arm64 ;;
  amd64|x86_64) arch=amd64 ;;
  *) echo "Docker reports an unsupported processor; this kit has amd64 and arm64 images." >&2; exit 1 ;;
esac
image=$(ls "$kit"/images/5xb-beta-*-"$arch".tar.gz | head -1)
[[ -f "$image" ]] || { echo "No $arch image in $kit/images." >&2; exit 1; }
echo "Loading $(basename "$image") into Docker..."
gunzip -c "$image" | docker load
