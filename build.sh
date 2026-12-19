#!/usr/bin/env bash
# Builds the agent for the server (bin/kite) and the Windows PC (bin/kite.exe, tray app), then the Android APK.
set -euo pipefail
cd "$(dirname "$0")"
V=$(grep -o 'const version = "[^"]*"' agent/version.go 2>/dev/null | cut -d'"' -f2 || true)
mkdir -p bin
(cd agent && go vet ./... && GOOS=windows go vet ./... \
  && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o ../bin/kite . \
  && GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -H windowsgui" -o ../bin/kite.exe .)
ls -l bin/
[ "${1:-}" = "--no-apk" ] || android/build.sh
