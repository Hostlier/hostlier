package workflow

import (
	"embed"
	"io/fs"
)

// bundledProtocol keeps standalone SDKs aligned with controller deployment validation.
//
//go:embed types.go result.go lifecycle.go validate.go product.go
var bundledProtocol embed.FS

// Sources supplies the protocol implementation as a private part of the single Go SDK.
func Sources() fs.FS { return bundledProtocol }
