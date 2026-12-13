#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
root=$(pwd)
rm -rf "$root/dist/booba" "$root/dist/ntwebterm" "$root/dist/ghostty-web"
mkdir -p "$root/dist"
cd examples/player
go tool booba-assets --no-index "$root/dist"
go tool ntvideo-assets "$root/dist" --force
cp "$root/web/index.html" "$root/dist/"
GOOS=js GOARCH=wasm go build -mod=readonly -o "$root/dist/app.wasm" .
