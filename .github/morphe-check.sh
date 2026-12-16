#!/usr/bin/env bash
# Checks that a Morphe CLI release still does what tv-patcher needs from it, before an image with it
# is published: list-patches prints the lines the patch list is parsed from, and patch takes our
# flags, writes an APK and writes a result.json we can read.
#
#   morphe-check.sh <morphe.jar> <patches.mpp> <any.apk>
set -euo pipefail
jar=$1 mpp=$2 apk=$3
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

java -jar "$jar" list-patches --patches "$mpp" -p -v > "$work/list.txt"
for line in 'Name: ' 'Enabled: ' 'Description: ' 'Package name: '; do
  grep -q -e "$line" "$work/list.txt" || { echo "::error::list-patches no longer prints '$line' (see internal/patches/bundle.go)"; exit 1; }
done
echo "list-patches: ok"

if ! java -jar "$jar" patch -p "$mpp" -r "$work/result.json" -o "$work/patched.apk" "$apk" > "$work/patch.txt" 2>&1; then
  tail -40 "$work/patch.txt"
  echo "::error::morphe patch failed"
  exit 1
fi
[ -s "$work/patched.apk" ] || { echo "::error::morphe patch wrote no APK"; exit 1; }
jq -e '.success == true and (.failedPatches | type) == "array"' "$work/result.json" > /dev/null \
  || { echo "::error::result.json is not what internal/morphe reads"; cat "$work/result.json"; exit 1; }
echo "patch: ok"
