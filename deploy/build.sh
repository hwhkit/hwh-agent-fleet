#!/bin/sh
# Cross-compile release binaries with the version baked in.
#   deploy/build.sh            -> dist/<os>-<arch>/fleet-{hub,daemon}
#   VERSION=v0.4.0 deploy/build.sh
set -eu
cd "$(dirname "$0")/.."
VERSION=${VERSION:-$(git describe --tags --always --dirty)}
LDFLAGS="-s -w -X main.version=$VERSION"
for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64; do
	os=${target%/*}; arch=${target#*/}; ext=""
	[ "$os" = windows ] && ext=.exe
	out="dist/$os-$arch"
	mkdir -p "$out"
	for cmd in fleet-hub fleet-daemon; do
		CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "$LDFLAGS" -o "$out/$cmd$ext" "./cmd/$cmd"
	done
	echo "built $out ($VERSION)"
done
( cd dist && sha256sum */fleet-* > SHA256SUMS ) 2>/dev/null || ( cd dist && shasum -a 256 */fleet-* > SHA256SUMS )
