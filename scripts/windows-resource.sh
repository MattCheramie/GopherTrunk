#!/usr/bin/env bash
# Generate the Windows resource objects for gophertrunk.exe (issue #1460).
#
#   scripts/windows-resource.sh <version> [arch[,arch...]]
#
# Writes cmd/gophertrunk/rsrc_windows_<arch>.syso (default: amd64,arm64).
# The Go toolchain links a .syso that sits in a package's directory into
# that package's binary, and picks the right one by the file name's
# _windows_<arch> suffix, so a plain `go build ./cmd/gophertrunk` for
# Windows afterwards produces an executable that carries:
#
#   - a version resource: what Explorer shows under Properties > Details
#     (product name, description, version, original file name), and what
#     tells an operator which build a stray gophertrunk.exe is;
#   - an application manifest: runs as the invoking user (no elevation),
#     long paths enabled, declared for Windows 10 and later.
#
# A Go binary has neither unless a resource is linked in. Both are things
# an unsigned executable is expected to have; they are not a code
# signature and do not replace one.
#
# <version> is the build's version string (v1.4.9, pr-123-abc1234, ...).
# The four-part numeric version Windows wants is X.Y.Z.0 for a vX.Y.Z
# release and 0.0.0.0 for anything else.
#
# The generated objects are build products (.gitignore) and are made by
# the release and PR-installer workflows. A Windows build without them
# works the same; it only lacks the resource.
set -euo pipefail

# Pinned: `go run pkg@version` verifies the module against the Go checksum
# database, and nothing is added to this repository's go.mod.
GO_WINRES="github.com/tc-hib/go-winres@v0.3.3"

VERSION="${1:?usage: scripts/windows-resource.sh <version> [arch[,arch...]]}"
ARCHES="${2:-amd64,arm64}"

if [[ ! "$VERSION" =~ ^[A-Za-z0-9._+-]+$ ]]; then
  echo "windows-resource: version '$VERSION' has characters outside [A-Za-z0-9._+-]" >&2
  exit 1
fi
if [[ "$VERSION" =~ ^v([0-9]+)\.([0-9]+)\.([0-9]+)$ ]]; then
  FIXED="${BASH_REMATCH[1]}.${BASH_REMATCH[2]}.${BASH_REMATCH[3]}.0"
else
  FIXED="0.0.0.0"
fi

cd "$(dirname "$0")/.."
# Relative paths only: on a Windows runner this script runs under Git Bash
# and go.exe is a native program.
mkdir -p dist/winres
sed -e "s/@VERSION@/${VERSION}/g" -e "s/@FIXED@/${FIXED}/g" \
  installer/windows/winres.json.in > dist/winres/winres.json

# The tool runs on the build machine whatever the target is, so a caller
# cross-compiling (GOOS / GOARCH in its environment) must not pass that on.
env -u GOOS -u GOARCH -u GOFLAGS CGO_ENABLED=0 \
  go run "$GO_WINRES" make --in dist/winres/winres.json --arch "$ARCHES" --out cmd/gophertrunk/rsrc

echo "windows-resource: version ${VERSION} (${FIXED}) for ${ARCHES}:"
ls -l cmd/gophertrunk/rsrc_windows_*.syso
