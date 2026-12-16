#!/usr/bin/env bash
# Fails if the app uses something newer than Android 11 (API 30, what an NVIDIA Shield runs) outside Newer.java.
# javac does not know about API levels, so: compile Newer.java against the normal platform, then everything else
# against the API 30 one, with only Newer's classes to link to. That compile uses the API 30 jar as the boot class
# path, not --release: with --release, java.* comes from the desktop JDK, and a method Android only got later (such
# as Arrays.compareUnsigned, Android 13) compiles fine and crashes on the TV. Needs ANDROID_HOME with both platforms.
set -euo pipefail

cd "$(dirname "$0")"
: "${ANDROID_HOME:?set ANDROID_HOME to the Android SDK}"
MIN="$ANDROID_HOME/platforms/android-30/android.jar"
NEW="$ANDROID_HOME/platforms/${TVAGENT_PLATFORM:-android-35}/android.jar"
BT="$ANDROID_HOME/build-tools/$(ls "$ANDROID_HOME/build-tools" | grep -E '^[0-9.]+$' | sort -V | tail -1)"
[ -f "$MIN" ] || { echo "install it first: sdkmanager 'platforms;android-30'" >&2; exit 1; }

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/newer" "$tmp/rest"
src=src/com/sloccy/tvagent
javac -source 8 -target 8 -Xlint:-options -bootclasspath "$NEW:$BT/core-lambda-stubs.jar" -d "$tmp/newer" "$src/Newer.java"
rest=()
for f in "$src"/*.java; do
  [ "$(basename "$f")" = Newer.java ] || rest+=("$f")
done
javac -source 8 -target 8 -Xlint:-options -bootclasspath "$MIN:$BT/core-lambda-stubs.jar" -classpath "$tmp/newer" -d "$tmp/rest" "${rest[@]}"
echo "ok: nothing newer than API 30 outside Newer.java"
