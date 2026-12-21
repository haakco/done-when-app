#!/usr/bin/env bash
# Build MeetingHUD and wrap the binary in a .app bundle.
#
# The bundle lands in dist/ inside the checkout on purpose: the app walks up
# from its own location to find the workspace (meetings/ + meeting-hud.db), so a
# build that lives in the repo finds meeting data without configuration.
# Moving it elsewhere (/Applications) still works — set MEETING_HUD_ROOT or
# pick the folder from the HUD menu.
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

# Ad-hoc signature: enough for the app to launch locally and keep its
# UserDefaults identity across rebuilds.
codesign --force --sign - "$APP" >/dev/null

echo "Built $APP"
