#!/usr/bin/env bash
# Build the GoQuark.app launcher stub that goquark embeds on macOS.
# Usage:
#   ./scripts/build-launcher-stub.sh            # arm64 and amd64
#   ./scripts/build-launcher-stub.sh arm64      # one GOARCH
# Writes internal/launcher/stubbin/darwin_<arch>/goquark-launcher-stub. Run it
# before `go build` of a darwin goquark; without it `goquark app install`
# reports that the build has no launcher.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

archs=("$@")
if [[ ${#archs[@]} -eq 0 ]]; then
  archs=(arm64 amd64)
fi
for arch in "${archs[@]}"; do
  out="internal/launcher/stubbin/darwin_${arch}/goquark-launcher-stub"
  CGO_ENABLED=0 GOOS=darwin GOARCH="$arch" \
    go build -trimpath -ldflags "-s -w" -o "$out" ./internal/launcher/stub
  echo "ok: $out"
done
