package config

import (
	"io"
	"os"
	"strings"
)

// ParseDotEnvFile reads one bounded .env file into literal KEY -> VALUE entries.
func ParseDotEnvFile(path string) (map[string]string, error) {
	file, err := os.Open(path)
	// Preserve filesystem errors so callers can report missing or unreadable env files clearly.
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 1024*1024+1))
	// Stop if reading the bounded env file fails.
	if err != nil {
		return nil, err
	}
	// Reject env files larger than Hostlier's 1 MiB configuration limit.
	if len(data) > 1024*1024 {
		return nil, invalid("Env file exceeds 1 MiB")
	}
	parsed, err := parseDotEnvVars(data)
	// Propagate strict .env syntax or value-limit errors.
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(parsed))
	// Extract string values for secret import callers.
	for k, v := range parsed {
		out[k] = v.String
	}
	return out, nil
}

// EnvKeyToSecretName normalizes an environment variable key into a valid Hostlier secret name.
func EnvKeyToSecretName(key, prefix string) (string, error) {
	normalized := normalizeEnvKeySegment(key)
	// Reject env keys that contain no usable identifier characters.
	if normalized == "" {
		return "", invalid("Invalid environment variable name: " + key)
	}
	name := strings.TrimSpace(prefix) + normalized
	// Enforce Hostlier's strict secret identifier contract.
	if !secretRE.MatchString(name) {
		return "", invalid("Invalid derived secret name: " + name)
	}
	return name, nil
}

// normalizeEnvKeySegment converts UPPER_SNAKE_CASE keys to lowercase hyphenated secret segments.
func normalizeEnvKeySegment(key string) string {
	var b strings.Builder
	prevDash := false
	// Lowercase letters and collapse underscores/hyphens into single dashes.
	for _, r := range strings.ToLower(strings.TrimSpace(key)) {
		if r == '_' || r == '-' {
			if b.Len() > 0 && !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
			continue
		}
		b.WriteRune(r)
		prevDash = false
	}
	return strings.Trim(b.String(), "-")
}
