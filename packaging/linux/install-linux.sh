#!/bin/bash
# Remo Panel — Linux セットアップ（.deb を使わないディストリビューション向け）
#
#   sudo ./install-linux.sh                    インストール / 更新
#   sudo ./install-linux.sh uninstall          アンインストール（設定は残す）
#   sudo ./install-linux.sh uninstall --purge  設定とサービス用ユーザーも削除
#
# systemd のサービス remo-panel として、専用ユーザー remo-panel で動かします。
# Debian / Ubuntu / Raspberry Pi OS では .deb のほうが apt で管理できて便利です。
set -euo pipefail

BIN=/usr/local/bin/remo-panel
UNIT=/etc/systemd/system/remo-panel.service
STATE=/var/lib/remo-panel
here="$(cd "$(dirname "$0")" && pwd)"

if [ "$(id -u)" != 0 ]; then
  exec sudo "$0" "$@"
fi
if ! command -v systemctl >/dev/null || [ ! -d /run/systemd/system ]; then
  echo "systemd が見つかりません。$here/remo-panel を直接起動してください。" >&2
  exit 1
fi

if [ "${1:-}" = "uninstall" ]; then
  systemctl disable --now remo-panel.service 2>/dev/null || true
  rm -f "$BIN" "$UNIT"
  systemctl daemon-reload
  if [ "${2:-}" = "--purge" ]; then
    rm -rf "$STATE"
    userdel remo-panel 2>/dev/null || true
    echo "Remo Panel をアンインストールし、設定も削除しました。"
  else
    echo "Remo Panel をアンインストールしました。設定 ($STATE) は残しています。"
  fi
  exit 0
fi

# .deb 版と両方入れると、同じ名前のサービスが2つになります。
if command -v dpkg-query >/dev/null && dpkg-query -W -f='${Status}' remo-panel 2>/dev/null | grep -q "install ok"; then
  echo ".deb 版の Remo Panel がインストールされています。更新は .deb で行ってください。" >&2
  exit 1
fi

[ -f "$here/remo-panel" ] || { echo "$here/remo-panel が見つかりません" >&2; exit 1; }

if ! getent passwd remo-panel >/dev/null; then
  nologin=$(command -v nologin || echo /bin/false)
  useradd --system --user-group --home-dir "$STATE" --no-create-home \
    --shell "$nologin" --comment "Remo Panel" remo-panel
fi

# 稼働中でも置き換えられるよう、別名でコピーしてから入れ替えます。
install -m 755 "$here/remo-panel" "$BIN.new"
mv -f "$BIN.new" "$BIN"
sed "s#@BIN@#$BIN#" "$here/remo-panel.service" > "$UNIT"
chmod 644 "$UNIT"

systemctl daemon-reload
systemctl enable remo-panel.service >/dev/null 2>&1
systemctl restart remo-panel.service

for _ in $(seq 20); do
  systemctl is-active --quiet remo-panel.service && break
  sleep 0.25
done
if ! systemctl is-active --quiet remo-panel.service; then
  echo "起動に失敗しました。ログを確認してください: journalctl -u remo-panel" >&2
  exit 1
fi
cat "$here/after-install.txt"
