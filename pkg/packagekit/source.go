package packagekit

import (
	"embed"
	"io/fs"
)

// bundledTransport preserves the original package protocol inside the unified SDK.
//
//go:embed types.go serve.go protocol.go describe.go
var bundledTransport embed.FS

// Sources supplies only compatibility transport, not a second public SDK installation.
func Sources() fs.FS { return bundledTransport }
