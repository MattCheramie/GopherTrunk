#!/usr/bin/env bash
# Build a Windows portable ZIP from a staged directory and check it
# (issue #1460). The standalone web consoles (gophertrunk-web/) are left
# out: Defender removed the v1.4.8 ZIP as Program:Script/Wacapew.A!ml,
# their JavaScript was its only script content, and gophertrunk.exe
# serves the same consoles from its embedded copy.
#
# Usage: scripts/windows-portable-zip.sh <staged dir> <name>
#   writes dist/<name>/ and dist/<name>.zip, then runs
#   scripts/check-windows-zip.py on the ZIP.
#
# Release.yml and the PR installer workflow both call this, so the PR
# build checks the archive the release will publish.
set -eu

if [ "$#" -ne 2 ]; then
  echo "usage: $0 <staged dir> <name>" >&2
  exit 2
fi
src="$1"
name="$2"
out="dist/${name}"

rm -rf "$out" "dist/${name}.zip"
mkdir -p "$out"
cp -r "$src"/. "$out"/
rm -rf "$out/gophertrunk-web"

PY="$(command -v python3 || command -v python)"
if command -v 7z >/dev/null 2>&1; then
  (cd dist && 7z a "${name}.zip" "${name}" >/dev/null)
else
  (cd dist && "$PY" -m zipfile -c "${name}.zip" "${name}")
fi
"$PY" scripts/check-windows-zip.py "dist/${name}.zip"
