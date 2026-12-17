#!/bin/sh
# Builds the sample plugins with the standard Go toolchain (no TinyGo, no
# network): every folder in examples/ becomes examples/<name>/<name>.wasm.
# Usage: sh plugins/build.sh   (from anywhere)
set -e
cd "$(dirname "$0")"
for dir in examples/*/; do
  name=$(basename "$dir")
  GOOS=wasip1 GOARCH=wasm go vet "./examples/$name"
  GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -trimpath -ldflags="-s -w" -o "examples/$name/$name.wasm" "./examples/$name"
  echo "built examples/$name/$name.wasm"
done
