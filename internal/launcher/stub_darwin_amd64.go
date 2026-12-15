package launcher

import "embed"

// stubFS holds the launcher stub for this GOARCH when the build made one
// (scripts/build-launcher-stub.sh); the committed .gitkeep keeps the
// directory, so builds without it still compile.
//
//go:embed all:stubbin/darwin_amd64
var stubFS embed.FS

const stubDir = "stubbin/darwin_amd64"
