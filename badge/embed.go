// Package badge contains the supported badge firmware app and deployment tools.
package badge

import "embed"

// Assets contains only the project-owned device payload. Menu restoration uses
// the original captured on the badge; no stock firmware menu is bundled.
//
//go:embed beacon/*.py beacon/icon.png menu/*.py
var Assets embed.FS
