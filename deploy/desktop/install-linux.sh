#!/bin/sh
# Install desktop integration for this user only. No systemd service or root.
set -eu
root="$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)"
config="${XDG_CONFIG_HOME:-$HOME/.config}"
data="${XDG_DATA_HOME:-$HOME/.local/share}"
lib="$HOME/.local/lib/openplayx-connector"
entry="$data/applications/openplayx-connector.desktop"
icon="$data/icons/hicolor/256x256/apps/openplayx-connector.png"
if [ "${1:-}" = --uninstall ]; then
  if [ -x "$lib/openplayx-connector" ]; then "$lib/openplayx-connector" desktop --action stop || true; fi
  rm -f "$entry" "$icon" "$config/autostart/openplayx-connector.desktop"
  rm -f "$lib/openplayx-connector"
  rmdir "$lib" 2>/dev/null || true
  echo 'Desktop integration removed. Configuration and account binding are preserved.'
  exit 0
fi
[ "$(uname -s)" = Linux ] || { echo 'This installer requires Linux.' >&2; exit 1; }
[ -x "$root/openplayx-connector" ] || { echo 'Extract the Linux release archive before running this script.' >&2; exit 1; }
mkdir -p "$lib" "$(dirname "$entry")" "$(dirname "$icon")"
# Install atomically; an existing running process can finish using the old inode.
install -m 0755 "$root/openplayx-connector" "$lib/openplayx-connector.new"
mv -f "$lib/openplayx-connector.new" "$lib/openplayx-connector"
install -m 0644 "$root/deploy/desktop/linux-icon.png" "$icon"
quoted="$(printf '%s' "$lib/openplayx-connector" | sed 's/\\/\\\\/g;s/"/\\"/g;s/\$/\\$/g;s/`/\\`/g;s/%/%%/g')"
cat > "$entry" <<EOF
[Desktop Entry]
Type=Application
Name=OpenPlayX Connector
Comment=Connect your home services
Exec="$quoted" desktop
Icon=openplayx-connector
Terminal=false
Categories=Network;
StartupNotify=false
Actions=Open;Quit;

[Desktop Action Open]
Name=Open management page
Name[zh_CN]=打开管理页面
Exec="$quoted" desktop

[Desktop Action Quit]
Name=Quit Connector
Name[zh_CN]=退出 Connector
Exec="$quoted" desktop --action stop
EOF
chmod 0644 "$entry"
if command -v update-desktop-database >/dev/null 2>&1; then update-desktop-database "$data/applications"; fi
if command -v gtk-update-icon-cache >/dev/null 2>&1; then gtk-update-icon-cache -f -t "$data/icons/hicolor" >/dev/null 2>&1 || true; fi
echo 'Installed. Open OpenPlayX Connector from your application menu.'
echo 'The tray requires StatusNotifier/AppIndicator support (GNOME may require an extension).'
