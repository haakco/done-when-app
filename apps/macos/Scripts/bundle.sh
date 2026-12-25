#!/usr/bin/env bash
# Build MeetingHUD and wrap the binary in a .app bundle.
# Local storage lives in Application Support (DoneWhen/) and syncs with Done When.
set -euo pipefail

CONFIGURATION="${1:-release}"
# CDPATH= and -P: with CDPATH set in the environment, `cd` echoes the directory
# it resolved to, which would otherwise be captured here alongside pwd.
PACKAGE_DIR="$(CDPATH= cd -P -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
APP="$PACKAGE_DIR/dist/MeetingHUD.app"
ICON_BUILD="$PACKAGE_DIR/.build/icon/$CONFIGURATION"

"$PACKAGE_DIR/Scripts/build-icon-layers.sh"
mkdir -p "$ICON_BUILD"
xcrun actool "$PACKAGE_DIR/Resources/MeetingHUD.icon" \
    --compile "$ICON_BUILD" \
    --platform macosx \
    --target-device mac \
    --minimum-deployment-target 15.0 \
    --app-icon MeetingHUD \
    --include-all-app-icons \
    --output-partial-info-plist "$ICON_BUILD/partial.plist" \
    --output-format human-readable-text
test -s "$ICON_BUILD/Assets.car"
test -s "$ICON_BUILD/MeetingHUD.icns"

swift build --package-path "$PACKAGE_DIR" -c "$CONFIGURATION"
BINARY="$(swift build --package-path "$PACKAGE_DIR" -c "$CONFIGURATION" --show-bin-path)/MeetingHUD"

rm -rf "$APP"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"
cp "$BINARY" "$APP/Contents/MacOS/MeetingHUD"
cp "$PACKAGE_DIR/Resources/Info.plist" "$APP/Contents/Info.plist"
cp "$ICON_BUILD/Assets.car" "$ICON_BUILD/MeetingHUD.icns" "$APP/Contents/Resources/"

if [[ -n "${MACOS_SIGN_IDENTITY:-}" ]]; then
  codesign --force --options runtime --timestamp --sign "$MACOS_SIGN_IDENTITY" "$APP"
  codesign --verify --deep --strict "$APP"
else
  # Ad-hoc signature: enough for the app to launch locally and keep its
  # UserDefaults identity across rebuilds.
  codesign --force --sign - "$APP" >/dev/null
fi

if [[ -n "${BUNDLE_ZIP_OUT:-}" ]]; then
  mkdir -p "$(dirname -- "$BUNDLE_ZIP_OUT")"
  rm -f "$BUNDLE_ZIP_OUT"
  ditto -c -k --keepParent "$APP" "$BUNDLE_ZIP_OUT"
fi

if [[ -n "${MACOS_SIGN_IDENTITY:-}" && -n "${BUNDLE_ZIP_OUT:-}" && -n "${APPLE_API_KEY_PATH:-}" && -n "${APPLE_API_KEY_ID:-}" && -n "${APPLE_API_ISSUER:-}" ]]; then
  xcrun notarytool submit "$BUNDLE_ZIP_OUT" \
    --key "$APPLE_API_KEY_PATH" \
    --key-id "$APPLE_API_KEY_ID" \
    --issuer "$APPLE_API_ISSUER" \
    --wait
  xcrun stapler staple "$APP"
  rm -f "$BUNDLE_ZIP_OUT"
  ditto -c -k --keepParent "$APP" "$BUNDLE_ZIP_OUT"
fi

echo "Built $APP"
