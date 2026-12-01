#!/bin/bash
# Builds the macOS installer: one universal (Apple Silicon + Intel) .pkg.
# Needs macOS for lipo, pkgbuild and productbuild.
#
#   packaging/macos/build-pkg.sh <version> <arm64 binary> <amd64 binary> <out.pkg>
#
# The package is unsigned. Users open it once via System Settings →
# Privacy & Security → "Open Anyway" (see README).
set -euo pipefail

version="$1"; arm64="$2"; amd64="$3"; out="$4"
here="$(cd "$(dirname "$0")" && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

# --- payload -----------------------------------------------------------------
root="$work/root"
install -d "$root/usr/local/bin" "$root/Library/LaunchAgents"
lipo -create -output "$root/usr/local/bin/remo-panel" "$arm64" "$amd64"
chmod 755 "$root/usr/local/bin/remo-panel"
install -m 755 "$here/remo-panel-uninstall" "$root/usr/local/bin/remo-panel-uninstall"
install -m 644 "$here/local.remo-panel.plist" "$root/Library/LaunchAgents/local.remo-panel.plist"
plutil -lint "$root/Library/LaunchAgents/local.remo-panel.plist" >/dev/null
# pkgbuild packs extended attributes (quarantine and the like) into the
# payload as AppleDouble "._" entries; clear them. /usr/bin/xattr because a
# Homebrew xattr may shadow it. com.apple.provenance, which recent macOS puts
# on files made by some apps, cannot be cleared; the check at the end catches
# it. CI runners do not set it.
find "$root" -exec /usr/bin/xattr -c {} +

# Installer's version numbers are dotted digits only: v1.2.0-rc1 -> 1.2.0.
ver="${version#v}"
ver="${ver%%-*}"
case "$ver" in [0-9]*) ;; *) ver="0.0.0" ;; esac

# --- component package -------------------------------------------------------
scripts="$work/scripts"
cp -R "$here/scripts" "$scripts"
chmod 755 "$scripts/"*
find "$scripts" -exec /usr/bin/xattr -c {} +
pkgbuild --quiet \
  --root "$root" \
  --scripts "$scripts" \
  --identifier local.remo-panel \
  --version "$ver" \
  --install-location / \
  --ownership recommended \
  "$work/component.pkg"

# --- product archive (title, welcome/conclusion, arch, OS check) ------------
sed "s/@VERSION@/$ver/" "$here/distribution.xml" > "$work/distribution.xml"
productbuild --quiet \
  --distribution "$work/distribution.xml" \
  --resources "$here/resources" \
  --package-path "$work" \
  "$out"

if pkgutil --payload-files "$out" | grep -q '/\._'; then
  echo "warning: $out contains AppleDouble (._) entries from extended attributes" >&2
  [ "${STRICT_PAYLOAD:-}" = 1 ] && exit 1
fi
echo "built $out ($(lipo -archs "$root/usr/local/bin/remo-panel"))"
