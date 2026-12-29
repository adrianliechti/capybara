#!/bin/sh
# Writes kernel/font.go. Only needed after a change to the characters.
set -eu
cd "$(dirname "$0")/../.."
here=$PWD
terminal=${TERMINAL:-../terminal}
symbols=$(go run ./tools/font/symbols)
(cd "$terminal" && go run "$here/tools/font/main.go" "$symbols") >"$here/kernel/font.go.tmp"
mv kernel/font.go.tmp kernel/font.go
gofmt -w kernel/font.go
