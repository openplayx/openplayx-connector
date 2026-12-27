#!/usr/bin/env bash
# Universal desktop app + drag-to-Applications DMG. No installation on this Mac.
# Optional: OPX_MACOS_SIGN_IDENTITY (Developer ID) and OPX_NOTARY_PROFILE.
set -euo pipefail
umask 077
root="$(cd "$(dirname "$0")/.." && pwd)"
out="${1:-$root/dist}"
mkdir -p "$out"
out="$(cd "$out" && pwd)"
version="${VERSION:-$(cat "$root/VERSION")}"
short="${OPX_SOURCE_SHA:-$(git -C "$root" rev-parse HEAD)}"
commit="$short"
short="${short:0:10}"
work="$(mktemp -d)"
source "$root/scripts/macos-signing.sh"
trap 'connector_signing_cleanup; rm -rf "$work"' EXIT
connector_signing_init "$work"
for arch in amd64 arm64; do
  (cd "$root/src" && CGO_ENABLED=0 GOOS=darwin GOARCH="$arch" go build -tags http2legacy -trimpath \
    -ldflags "-s -w -X main.version=$version -X main.commit=$commit" -o "$work/$arch" .)
done
app="$work/OpenPlayX Connector.app"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
lipo -create "$work/amd64" "$work/arm64" -output "$app/Contents/MacOS/openplayx-connector"
sdk="$(xcrun --sdk macosx --show-sdk-path)"
for arch in x86_64 arm64; do
  xcrun swiftc -O -swift-version 6 -strict-concurrency=complete -warnings-as-errors -sdk "$sdk" -target "$arch-apple-macosx12.0" "$root/deploy/desktop/Launcher.swift" -o "$work/launcher-$arch"
done
lipo -create "$work/launcher-x86_64" "$work/launcher-arm64" -output "$app/Contents/MacOS/Connector"
chmod 0755 "$app/Contents/MacOS/openplayx-connector" "$app/Contents/MacOS/Connector"
cp "$root/deploy/desktop/AppIcon.icns" "$app/Contents/Resources/AppIcon.icns"
cp "$root/deploy/desktop/status-icon.png" "$app/Contents/Resources/status-icon.png"
cp "$root/COPYING" "$app/Contents/Resources/COPYING"
cat > "$app/Contents/Resources/SOURCE.txt" <<SRC
OpenPlayX Connector $version
Source: https://github.com/openplayx/openplayx-connector @ ${OPX_SOURCE_SHA:-$(git -C "$root" rev-parse HEAD)}
License: GPL-3.0-or-later; see COPYING. Source must accompany redistribution.
SRC
cat > "$app/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>com.openplayx.connector</string>
<key>CFBundleName</key><string>OpenPlayX Connector</string>
<key>CFBundleDisplayName</key><string>OpenPlayX Connector</string>
<key>CFBundleExecutable</key><string>Connector</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>CFBundleShortVersionString</key><string>$version</string>
<key>CFBundleVersion</key><string>$version</string>
<key>CFBundleIconFile</key><string>AppIcon</string>
<key>LSMinimumSystemVersion</key><string>12.0</string>
<key>LSUIElement</key><true/>
<key>NSHighResolutionCapable</key><true/>
<key>NSLocalNetworkUsageDescription</key><string>Connect to the home services you share through OpenPlayX Connector.</string>
</dict></plist>
PLIST
chmod -R a+rX "$app"
plutil -lint "$app/Contents/Info.plist" >/dev/null
if [ -n "${OPX_MACOS_SIGN_IDENTITY:-}" ]; then
  codesign --force --timestamp --options runtime --sign "$OPX_MACOS_SIGN_IDENTITY" "$app/Contents/MacOS/openplayx-connector"
  codesign --force --timestamp --options runtime --sign "$OPX_MACOS_SIGN_IDENTITY" "$app"
else
  # An ad-hoc signature makes the universal Mach-O runnable; it does not grant
  # Developer ID trust or replace notarization for downloaded applications.
  codesign --force --sign - "$app/Contents/MacOS/openplayx-connector"
  codesign --force --sign - "$app"
fi
codesign --verify --deep --strict "$app"
"$app/Contents/MacOS/openplayx-connector" version
if [ -n "$connector_notary_key" ] || [ -n "${OPX_NOTARY_PROFILE:-}" ]; then
  : "${OPX_MACOS_SIGN_IDENTITY:?notarization requires Developer ID signing}"
  ditto -c -k --keepParent "$app" "$work/notarize-app.zip"
  connector_notarize "$work/notarize-app.zip" "$work/app-notarization.json"
  xcrun stapler staple "$app"
  xcrun stapler validate "$app"
fi
stage="$work/dmg"
mkdir -p "$stage"
ditto "$app" "$stage/OpenPlayX Connector.app"
ln -s /Applications "$stage/Applications"
cat > "$stage/Read me.txt" <<'README'
Drag OpenPlayX Connector to Applications, then open it.
The compact browser page opens automatically. Closing the tab keeps Connector running.
Reopen the app to return to the page; use Quit Connector on the page to stop it.
Before replacing or removing the app, quit Connector from the browser page.
Configuration is stored separately in ~/Library/Application Support/openplayx-connector.
Removing the app preserves configuration and account binding.

README
if [ -z "${OPX_MACOS_SIGN_IDENTITY:-}" ]; then
  printf '\nThis preview is ad-hoc signed, not Developer ID signed or notarized.\n' >> "$stage/Read me.txt"
fi
chmod 0755 "$stage"
chmod 0644 "$stage/Read me.txt"
dmg="$out/openplayx-connector-$version-darwin-universal-$short.dmg"
hdiutil create -volname 'OpenPlayX Connector' -srcfolder "$stage" -fs HFS+ -format UDZO -imagekey zlib-level=9 -ov "$dmg" >/dev/null
hdiutil verify "$dmg" >/dev/null
if [ -n "${OPX_MACOS_SIGN_IDENTITY:-}" ]; then
  codesign --force --timestamp --sign "$OPX_MACOS_SIGN_IDENTITY" "$dmg"
fi
if [ -n "$connector_notary_key" ] || [ -n "${OPX_NOTARY_PROFILE:-}" ]; then
  connector_notarize "$dmg" "$work/dmg-notarization.json"
  xcrun stapler staple "$dmg"
  xcrun stapler validate "$dmg"
  spctl --assess --type execute "$app"
fi
chmod 0644 "$dmg"
(cd "$out" && shasum -a 256 "$(basename "$dmg")" > SHA256SUMS)
printf '%s\n' "$dmg"
