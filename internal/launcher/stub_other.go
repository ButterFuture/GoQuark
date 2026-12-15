//go:build !(darwin && (arm64 || amd64))

package launcher

import "embed"

// No launcher off macOS.
var stubFS embed.FS

const stubDir = ""
