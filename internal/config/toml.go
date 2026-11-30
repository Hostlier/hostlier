package config

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
	"gopkg.in/yaml.v3"
)

// IsTOMLPath reports whether path selects a TOML configuration document by extension.
func IsTOMLPath(path string) bool {
	return strings.EqualFold(filepath.Ext(path), ".toml")
}

// IsJSONPath reports whether path selects a JSON configuration document by extension.
func IsJSONPath(path string) bool {
	return strings.EqualFold(filepath.Ext(path), ".json")
}

// DecodeJSON validates strict JSON syntax before delegating to the bounded project decoder.
func DecodeJSON(data []byte, target any) error {
	// Enforce the same 1 MiB ceiling as YAML and TOML documents.
	if len(data) > 1024*1024 {
		return invalid("Configuration exceeds 1 MiB")
	}
	// Reject non-JSON YAML syntax when the caller explicitly supplied a .json file.
	if !json.Valid(data) {
		return invalid("Invalid JSON configuration")
	}
	return DecodeYAML(data, target)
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

// stripProjectSchema removes an optional editor-only top-level $schema string key before strict decoding.
func stripProjectSchema(root *yaml.Node) error {
	// Only top-level mapping documents can declare an editor $schema pointer.
	if root == nil || root.Kind != yaml.MappingNode {
		return nil
	}
	// Scan key/value pairs in place and remove a valid $schema string entry.
	for i := 0; i+1 < len(root.Content); i += 2 {
		// Ignore unrelated top-level project keys.
		if root.Content[i].Value != "$schema" {
			continue
		}
		val := root.Content[i+1]
		// Reject non-string or oversized $schema values instead of silently dropping them.
		if val.Kind != yaml.ScalarNode || val.Tag != "!!str" || len(val.Value) == 0 || len(val.Value) > 1024 {
			return invalid("$schema must be a non-empty string")
		}
		root.Content = append(root.Content[:i], root.Content[i+2:]...)
		return nil
	}
	return nil
}
