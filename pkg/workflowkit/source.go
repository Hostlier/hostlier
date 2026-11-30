package workflowkit

import (
	"embed"
	"io/fs"
)

// sources ships the dependency-free authoring SDK with the CLI, without generated copies.
//
//go:embed protocol.go workflow.go checkpoint.go deployment.go client.go client_approval.go client_transport.go
var sources embed.FS

// Sources exposes the exact SDK sources used by this Hostlier build for project-local installation.
func Sources() fs.FS { return sources }
