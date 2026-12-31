#!/usr/bin/env bash
# Builds build/Sightline.app for this Mac. Needs Apple's command line tools and Go. INSTALL=1 also copies it to /Applications.
set -euo pipefail
cd "$(dirname "$0")/.."
VERSION=0.8.0
mkdir -p build
swift build -c release >build/build.log 2>&1 || { grep error build/build.log || tail -20 build/build.log; exit 1; }
A=build/Sightline.app
rm -rf $A && mkdir -p $A/Contents/MacOS $A/Contents/Resources $A/Contents/Helpers
(cd ../server && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o ../mac/$A/Contents/Helpers/sightline ./cmd/sightline)
cp "$(swift build -c release --show-bin-path)/Sightline" $A/Contents/MacOS/
# The iPhone app's icon, with the rounded corners a Mac icon brings itself.
ICON=build/Sightline.iconset; rm -rf $ICON; mkdir -p $ICON
for s in 16 32 128 256 512; do
  sips -z $s $s ../ios/Sightline/Assets.xcassets/AppIcon.appiconset/*.png --out $ICON/icon_${s}x$s.png >/dev/null
  sips -z $((2 * s)) $((2 * s)) ../ios/Sightline/Assets.xcassets/AppIcon.appiconset/*.png --out $ICON/icon_${s}x$s@2x.png >/dev/null
done
iconutil -c icns $ICON -o $A/Contents/Resources/Sightline.icns
cat > $A/Contents/Info.plist <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>CFBundleIdentifier</key><string>dev.ifeelsam.sightline.mac</string>
  <key>CFBundleName</key><string>Sightline</string>
  <key>CFBundleExecutable</key><string>Sightline</string>
  <key>CFBundleIconFile</key><string>Sightline</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleShortVersionString</key><string>$VERSION</string>
  <key>CFBundleVersion</key><string>$VERSION</string>
  <key>LSMinimumSystemVersion</key><string>13.0</string>
  <key>LSApplicationCategoryType</key><string>public.app-category.video</string>
  <key>NSHighResolutionCapable</key><true/>
  <key>LSUIElement</key><true/> <!-- in the menu bar, not in the Dock -->
  <key>NSLocalNetworkUsageDescription</key><string>Sightline finds your hub on this network and shows its cameras.</string>
  <key>NSBonjourServices</key><array><string>_sightline._tcp</string></array>
  <!-- The hub speaks plain http on the home network. -->
  <key>NSAppTransportSecurity</key><dict><key>NSAllowsArbitraryLoads</key><true/></dict>
</dict></plist>
PLIST
codesign --force --sign - $A/Contents/Helpers/sightline
codesign --force --sign - $A
echo "built $PWD/$A"
if [ -n "${INSTALL:-}" ]; then rm -rf /Applications/Sightline.app; cp -R $A /Applications/; echo "installed in /Applications"; fi
