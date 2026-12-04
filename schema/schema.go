// Package schema embeds the canonical JSON Schema for Hostlier project manifests.
package schema

import _ "embed"

// HostlierJSON is the embedded Draft 2020-12 JSON Schema for .hostlier, hostlier.toml, and hostlier.json manifests.
//
//go:embed hostlier.schema.json
var HostlierJSON []byte
