package cli

import (
	"fmt"
	"strings"
)

// workloadInitRequested distinguishes an explicit scaffold from the existing discovery contract.
func (s *session) workloadInitRequested() bool {
	_, kindSelected := s.flags["kind"]
	_, addSelected := s.flags["add"]
	return kindSelected || addSelected
}

// workloadInitMode accepts one explicit creation or attachment mode.
func (s *session) workloadInitMode() (string, error) {
	_, kindSelected := s.flags["kind"]
	_, addSelected := s.flags["add"]
	// Separate modes prevent discovery options from changing an attachment target.
	if len(s.parsed.args) != 1 || kindSelected && addSelected {
		return "", fmt.Errorf("Use hostlier init --kind service|function|cron|memory|sidecar or --add cron|sidecar")
	}
	mode := s.flags["kind"]
	// Attachments require an existing parent and have their own allowed kinds.
	if addSelected {
		mode = s.flags["add"]
		// Nested independent workloads are not a supported deployment shape.
		if mode != "cron" && mode != "sidecar" {
			return "", fmt.Errorf("--add must be cron or sidecar")
		}
		return mode, nil
	}
	// Sidecar files can be passed to the existing attach command.
	switch mode {
	// Each recognized kind has its own options and output shape.
	case "service", "function", "cron", "memory", "sidecar":
		return mode, nil
	}
	return "", fmt.Errorf("--kind must be service, function, cron, memory or sidecar")
}

// workloadInitOptions documents the flags consumed by each mode.
func workloadInitOptions(mode string, adding bool) map[string]bool {
	allowed := map[string]bool{"kind": true, "add": true, "directory": true, "name": true, "dry-run": true, "json": true, "toon": true}
	options := map[string]string{
		"memory":   "export path protocols read-only",
		"service":  "image context architecture port route command args health-exec",
		"function": "runtime entry image context architecture port route idle-timeout timeout schedule time-zone auth-mode auth-secret auth-header",
		"sidecar":  "image context architecture port workload command args health-exec",
		"cron":     "schedule time-zone command args workflow workflow-input http-url http-method http-body timeout",
	}[mode]
	// An attached cron deliberately inherits its parent's source.
	if mode == "cron" && !adding {
		options += " image context architecture"
	}
	// Flag membership rejects incompatible options instead of silently dropping them.
	for _, key := range strings.Fields(options) {
		allowed[key] = true
	}
	return allowed
}

// validateWorkloadInitFlags keeps explicit scaffolds separate from discovery and package hooks.
func (s *session) validateWorkloadInitFlags() error {
	mode, err := s.workloadInitMode()
	// A mode must be known before choosing its allowed option set.
	if err != nil {
		return err
	}
	adding := s.flags["add"] != ""
	allowed := workloadInitOptions(mode, adding)
	// Stable ordering makes conflicting flag errors reproducible.
	for _, key := range sortedInitKeys(s.flags) {
		// All supplied options must affect the chosen scaffold.
		if !allowed[key] {
			return fmt.Errorf("Unsupported %s init option --%s", mode, key)
		}
		// Explicit empty values are errors, not permission to use an unrelated default.
		if strings.TrimSpace(s.flags[key]) == "" {
			return fmt.Errorf("--%s requires a nonempty value", key)
		}
	}
	// Additions need an explicit identity to avoid accidentally occupying a default name.
	if adding && s.flags["name"] == "" {
		return fmt.Errorf("--add %s requires --name NAME", mode)
	}
	return s.validateWorkloadInitSourceFlags()
}

// validateWorkloadInitSourceFlags rejects competing sources and ignored target constraints.
func (s *session) validateWorkloadInitSourceFlags() error {
	// A source must have exactly one preparation contract.
	if s.flags["image"] != "" && s.flags["context"] != "" {
		return fmt.Errorf("Choose --image or --context")
	}
	// Only local contexts can encode an explicit architecture in the source model.
	if architecture := s.flags["architecture"]; architecture != "" {
		// Keep targets independent of the laptop CPU.
		if architecture != "amd64" && architecture != "arm64" {
			return fmt.Errorf("Architecture must be amd64 or arm64")
		}
		// Registry image architecture is resolved at deployment time.
		if s.flags["context"] == "" && s.flags["kind"] != "function" {
			return fmt.Errorf("--architecture requires --context; registry images use the target server architecture")
		}
	}
	return nil
}
