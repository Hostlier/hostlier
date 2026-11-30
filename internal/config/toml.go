package config

import (
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
	"gopkg.in/yaml.v3"
)

// IsTOMLPath reports whether path selects a TOML configuration document by extension.
func IsTOMLPath(path string) bool {
	return strings.EqualFold(filepath.Ext(path), ".toml")
}

// DecodeTOML parses one bounded TOML document and validates it through the strict project schema.
func DecodeTOML(data []byte, target any) error {
	// Enforce the same 1 MiB ceiling as YAML documents.
	if len(data) > 1024*1024 {
		return invalid("Configuration exceeds 1 MiB")
	}
	var raw map[string]any
	// Reject malformed TOML, duplicate keys, or invalid dotted-key structures.
	if _, err := toml.Decode(string(data), &raw); err != nil {
		return invalid("Invalid TOML configuration")
	}
	// Convert the decoded TOML tree into canonical YAML so variable expansion and KnownFields stay identical.
	encoded, err := yaml.Marshal(raw)
	// Reject TOML values that cannot be serialized cleanly into canonical YAML.
	if err != nil {
		return invalid("Invalid TOML configuration")
	}
	return DecodeYAML(encoded, target)
}
