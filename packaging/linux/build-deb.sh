#!/bin/bash
# Builds the .deb for Debian / Ubuntu / Raspberry Pi OS.
#
#   packaging/linux/build-deb.sh <version> <amd64|arm64> <linux binary> <out.deb>
#
# Needs dpkg-deb (any Debian-based system, including the CI runners).
set -euo pipefail

version="$1"; arch="$2"; bin="$3"; out="$4"
here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

# Debian versions sort "~" before anything, so v1.2.0-rc1 -> 1.2.0~rc1 comes
# before 1.2.0, as a pre-release should.
ver="${version#v}"
ver="${ver//-/\~}"
case "$ver" in [0-9]*) ;; *) ver="0.0.0~$ver" ;; esac

root="$work/remo-panel"
install -D -m 755 "$bin" "$root/usr/bin/remo-panel"
install -d "$root/usr/lib/systemd/system"
sed 's#@BIN@#/usr/bin/remo-panel#' "$here/remo-panel.service" \
  > "$root/usr/lib/systemd/system/remo-panel.service"
chmod 644 "$root/usr/lib/systemd/system/remo-panel.service"
install -D -m 644 "$here/after-install.txt" "$root/usr/share/remo-panel/after-install.txt"
install -D -m 644 "$repo/LICENSE" "$root/usr/share/doc/remo-panel/copyright"

install -d "$root/DEBIAN"
for f in postinst prerm postrm; do
  install -m 755 "$here/deb/$f" "$root/DEBIAN/$f"
done
cat > "$root/DEBIAN/control" <<EOF
Package: remo-panel
Version: $ver
Architecture: $arch
Maintainer: kmr-gks <kmr-gks@users.noreply.github.com>
Installed-Size: $(du -sk "$root/usr" | cut -f1)
Section: utils
Priority: optional
Homepage: https://github.com/kmr-gks/nature-remo-desktop
Description: Local web control panel for Nature Remo
 A small resident server that operates Nature Remo smart remotes (aircon,
 lights, TV and learned IR signals) from buttons in a browser. It runs as
 the remo-panel systemd service on port 8080.
EOF

dpkg-deb --build --root-owner-group "$root" "$out" >/dev/null
echo "built $out"
dpkg-deb --info "$out" | sed -n '/Package:/,/Architecture:/p'
