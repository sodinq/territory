#!/usr/bin/env sh
# Build release archives and checksums into ./dist.
#
#   sh scripts/dist.sh <version> <module> <commit> <build-date>
#
# Targets: linux/amd64, linux/arm64, darwin/arm64, windows/amd64. Needs tar,
# a zip implementation and sha256sum (or shasum). POSIX shell only.
set -eu

version=${1:?version}
module=${2:?module}
commit=${3:-unknown}
build_date=${4:-unknown}

ldflags="-s -w -X ${module}/internal/version.Version=${version} -X ${module}/internal/version.GitCommit=${commit} -X ${module}/internal/version.BuildDate=${build_date}"

rm -rf dist
mkdir -p dist

for target in linux/amd64 linux/arm64 darwin/arm64 windows/amd64; do
  os=${target%/*}
  arch=${target#*/}
  ext=""
  [ "$os" = "windows" ] && ext=".exe"
  stage="dist/territory_${version}_${os}_${arch}"
  mkdir -p "$stage"
  for bin in territory-server territory-agent trctl; do
    GOOS=$os GOARCH=$arch go build -trimpath -ldflags "$ldflags" -o "$stage/$bin$ext" "./cmd/$bin"
  done
  if [ "$os" = "windows" ]; then
    (cd dist && zip -qr "territory_${version}_${os}_${arch}.zip" "territory_${version}_${os}_${arch}")
  else
    tar -czf "dist/territory_${version}_${os}_${arch}.tar.gz" -C dist "territory_${version}_${os}_${arch}"
  fi
  rm -rf "$stage"
done

(cd dist && sha256sum ./* > SHA256SUMS) 2>/dev/null || (cd dist && shasum -a 256 ./* > SHA256SUMS)
ls -l dist
