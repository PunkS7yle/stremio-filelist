#!/usr/bin/env bash
# Builds release archives into dist/: one per OS/architecture, plus SHA256SUMS.
# Windows archives also carry scripts/install-service.ps1, laid out so the script
# finds the binary when run from the extracted folder.
#
#   scripts/build-release.sh 0.1.7
set -euo pipefail

version="${1:?usage: build-release.sh VERSION}"
module=github.com/PunkS7yle/stremio-filelist
targets="windows/amd64 windows/arm64 linux/amd64 linux/arm64 darwin/amd64 darwin/arm64"

rm -rf dist
mkdir -p dist
for target in $targets; do
    os=${target%/*}
    arch=${target#*/}
    name="stremio-filelist_${version}_${os}_${arch}"
    stage="dist/$name"
    bin=stremio-filelist
    [ "$os" = windows ] && bin=stremio-filelist.exe

    mkdir -p "$stage"
    CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath \
        -ldflags "-s -w -X $module/internal/addon.Version=$version" -o "$stage/$bin" .
    cp README.md LICENSE "$stage/"
    if [ "$os" = windows ]; then
        mkdir -p "$stage/scripts"
        cp scripts/install-service.ps1 "$stage/scripts/"
        (cd dist && zip -qr "$name.zip" "$name")
    else
        tar -C dist -czf "dist/$name.tar.gz" "$name"
    fi
    rm -rf "$stage"
done
(cd dist && sha256sum -- * > SHA256SUMS)
ls -l dist
