#!/usr/bin/env bash
# Builds tvagent/out/tvagent.apk, the TV Patcher app that runs on each TV, with the Android SDK
# tools only (no Gradle, no libraries). Needs ANDROID_HOME, a JDK and zip.
#
# Signing: set TVAGENT_KEYSTORE to a PKCS#12 file (and TVAGENT_KEYSTORE_PASS) to sign every build
# with the same certificate, which is what lets Android update the app on a TV over the top of the
# previous build, silently. Without it this falls back to a throw-away key, which still gives a
# working APK but one a TV can only take after the old one is uninstalled by hand. CI holds the key
# as the TVAGENT_KEYSTORE_B64 repository secret. Losing it costs one uninstall and reinstall per TV.
#
# The version is the integer in ./version, bumped by hand whenever the app changes (CI refuses a
# change to the app without it): Android refuses to install a lower versionCode over a higher one,
# and the server only offers the app to a TV that has an older one.
set -euo pipefail

cd "$(dirname "$0")"
: "${ANDROID_HOME:?set ANDROID_HOME to the Android SDK}"

BT="$ANDROID_HOME/build-tools/$(ls "$ANDROID_HOME/build-tools" | grep -E '^[0-9.]+$' | sort -V | tail -1)"
# The platform to compile and target against. The newest one on a build machine can be a preview well ahead of any TV
# (CI once built against 37 for a TV on Android 14), so use the one this app is tested with when it is installed.
WANT="${TVAGENT_PLATFORM:-android-35}"
if [ -d "$ANDROID_HOME/platforms/$WANT" ]; then
  PLATFORM="$ANDROID_HOME/platforms/$WANT"
else
  PLATFORM="$ANDROID_HOME/platforms/$(ls "$ANDROID_HOME/platforms" | grep -E '^android-[0-9]+(\.[0-9]+)?$' | sort -V | tail -1)" # else the newest stable platform
fi
API=${PLATFORM##*android-}
API=${API%%[!0-9]*}
VERSION_CODE=${VERSION_CODE:-$(cat version)}
case $VERSION_CODE in
  ''|*[!0-9]*) echo "tvagent/version must be a plain integer, not '$VERSION_CODE'" >&2; exit 1 ;;
esac
if [ "$VERSION_CODE" -lt 1 ] || [ "$VERSION_CODE" -gt 2100000000 ]; then
  echo "tvagent/version must be between 1 and 2100000000, not $VERSION_CODE" >&2; exit 1
fi
echo "build-tools $(basename "$BT"), platform $(basename "$PLATFORM"), versionCode $VERSION_CODE"

rm -rf out && mkdir -p out/classes out/dex
JAR="$PLATFORM/android.jar"

"$BT/aapt2" compile --dir res -o out/res.zip
"$BT/aapt2" link -o out/base.apk -I "$JAR" --manifest AndroidManifest.xml out/res.zip \
  --min-sdk-version 31 --target-sdk-version "$API" \
  --version-code "$VERSION_CODE" --version-name "$VERSION_CODE"

javac --release 11 -Xlint:-options -classpath "$JAR" -d out/classes src/com/sloccy/tvagent/*.java
"$BT/d8" --release --min-api 31 --lib "$JAR" --output out/dex $(find out/classes -name '*.class')
(cd out/dex && zip -q ../base.apk classes.dex)

"$BT/zipalign" -f 4 out/base.apk out/aligned.apk
KS=${TVAGENT_KEYSTORE:-}
KS_PASS=${TVAGENT_KEYSTORE_PASS:-tvagent}
if [ -n "$KS" ] && [ -r "$KS" ]; then
  echo "signing with $KS, so TVs can take this as an update"
else
  echo "no TVAGENT_KEYSTORE: signing with a throw-away key, so a TV must uninstall the old app first" >&2
  KS=out/ks.p12
  KS_PASS=tvagent
  keytool -genkeypair -keystore "$KS" -storetype PKCS12 -alias k -keyalg RSA -keysize 2048 \
    -validity 10000 -dname "CN=tv-patcher tvagent" -storepass "$KS_PASS" -keypass "$KS_PASS" 2>/dev/null
fi
"$BT/apksigner" sign --ks "$KS" --ks-key-alias k --ks-pass "pass:$KS_PASS" \
  --out out/tvagent.apk out/aligned.apk
"$BT/apksigner" verify out/tvagent.apk
rm -f out/base.apk out/aligned.apk out/ks.p12 out/res.zip out/*.idsig
ls -l out/tvagent.apk
