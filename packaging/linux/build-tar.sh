#!/bin/bash
# Builds the Linux archive for distributions without .deb support:
# the binary plus install-linux.sh and the systemd unit.
#
#   packaging/linux/build-tar.sh <linux binary> <out.tar.gz>
set -euo pipefail

bin="$1"; out="$2"
here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

stage="$work/remo-panel"
install -d "$stage"
install -m 755 "$bin" "$stage/remo-panel"
install -m 755 "$here/install-linux.sh" "$stage/install-linux.sh"
install -m 644 "$here/remo-panel.service" "$here/after-install.txt" "$stage/"
install -m 644 "$repo/README.md" "$repo/LICENSE" "$stage/"

tar -C "$work" --owner=0 --group=0 -czf "$out" remo-panel 2>/dev/null \
  || tar -C "$work" -czf "$out" remo-panel # bsdtar (macOS) has no --owner
echo "built $out"
