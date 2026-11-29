#!/usr/bin/env bash
# Source from package-macos.sh. Uses the existing CI Developer ID bundle;
# Connector needs no provisioning profile or restricted entitlements.
connector_keychain=''
connector_old_keychains=()
connector_notary_key=''
connector_notary_id=''
connector_notary_issuer=''
connector_signing_init() {
  local work="$1"
  [ -n "${OPX_SIGNING_FILE:-}" ] || return 0
  : "${OPX_SIGNING_PASSWORD:?signing bundle password required}"
  mkdir -p "$work/signing"
  unzip -q "$OPX_SIGNING_FILE" -d "$work/signing"
  connector_notary_key="$work/signing/asc-api-key.p8"
  connector_notary_id="$(sed -n 's/^KEY_ID=\([A-Z0-9]\{10\}\)$/\1/p' "$work/signing/asc-api-key.txt")"
  connector_notary_issuer="$(grep -oiE '[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}' "$work/signing/asc-api-key.txt" | head -1)"
  [ -n "$connector_notary_id" ] && [ -n "$connector_notary_issuer" ] || { echo 'Invalid notarization key metadata' >&2; return 3; }
  while IFS= read -r path; do
    connector_old_keychains+=("$(printf '%s' "$path" | sed 's/^[[:space:]]*"//;s/"[[:space:]]*$//')")
  done < <(security list-keychains -d user)
  connector_keychain="$work/connector-signing.keychain-db"
  local password
  password="$(openssl rand -hex 32)"
  security create-keychain -p "$password" "$connector_keychain"
  security set-keychain-settings -lut 7200 "$connector_keychain"
  security unlock-keychain -p "$password" "$connector_keychain"
  security import "$work/signing/developer-id.p12" -k "$connector_keychain" -P "$OPX_SIGNING_PASSWORD" -T /usr/bin/codesign >/dev/null
  security set-key-partition-list -S apple-tool:,apple:,codesign: -s -k "$password" "$connector_keychain" >/dev/null
  security list-keychains -d user -s "$connector_keychain" "${connector_old_keychains[@]}"
  OPX_MACOS_SIGN_IDENTITY="$(security find-identity -v -p codesigning "$connector_keychain" | awk '/Developer ID Application/ {print $2; exit}')"
  [ -n "$OPX_MACOS_SIGN_IDENTITY" ] || { echo 'No Developer ID Application identity in bundle' >&2; return 4; }
}
connector_signing_cleanup() {
  if [ -n "$connector_keychain" ]; then
    security list-keychains -d user -s "${connector_old_keychains[@]}" >/dev/null 2>&1 || true
    security delete-keychain "$connector_keychain" >/dev/null 2>&1 || true
  fi
}
connector_notarize() {
  local target="$1" report="$2"
  if [ -n "$connector_notary_key" ]; then
    xcrun notarytool submit "$target" --key "$connector_notary_key" --key-id "$connector_notary_id" --issuer "$connector_notary_issuer" --wait --timeout 45m --output-format json > "$report"
  elif [ -n "${OPX_NOTARY_PROFILE:-}" ]; then
    xcrun notarytool submit "$target" --keychain-profile "$OPX_NOTARY_PROFILE" --wait --timeout 45m --output-format json > "$report"
  else
    return 0
  fi
  python3 -c 'import json,sys; assert json.load(open(sys.argv[1]))["status"] == "Accepted", "notarization failed"' "$report"
}
