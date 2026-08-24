#!/usr/bin/env bash
set -euo pipefail

version=${1:-dev}
out_dir=${2:-dist}
mkdir -p "$out_dir"
rm -f "$out_dir"/gptweb2api_* "$out_dir"/gptweb2api-smoke_* "$out_dir"/SHA256SUMS

for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64; do
  goos=${target%/*}
  goarch=${target#*/}
  suffix=""
  if [[ "$goos" == "windows" ]]; then
    suffix=".exe"
  fi

  server_output="$out_dir/gptweb2api_${version}_${goos}_${goarch}${suffix}"
  smoke_output="$out_dir/gptweb2api-smoke_${version}_${goos}_${goarch}${suffix}"

  echo "building server $goos/$goarch -> $server_output"
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
    go build -trimpath -ldflags='-s -w' -o "$server_output" ./cmd/gptweb2api

  echo "building smoke client $goos/$goarch -> $smoke_output"
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
    go build -trimpath -ldflags='-s -w' -o "$smoke_output" ./cmd/gptweb2api-smoke
done

(
  cd "$out_dir"
  sha256sum gptweb2api_* gptweb2api-smoke_* > SHA256SUMS
)
