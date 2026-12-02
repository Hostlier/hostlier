// Package project provides shared .hostlier manifest parsing, validation, and
// normalization helpers used across the Hostlier Go Cloud SDK packages.
package project

import (
	"bytes"
	"errors"
	"io"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// MaxDocument is Hostlier's 1 MiB project and request payload limit.
const MaxDocument = 1024 * 1024

var (
	// AppName matches a valid Hostlier application, secret, or export identifier.
	AppName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	// EnvName matches a valid environment variable or secret key identifier.
	EnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// StoredSecretName matches a valid stored secret name on the controller.
	StoredSecretName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,127}$`)
	// WorkflowDigestPattern matches a 64-hex-character SHA-256 workflow package digest.
	WorkflowDigestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

// Document wraps a rendered project mapping for sealed Hostlier SDK subpackage extensions.
type Document struct {
	Spec map[string]any
}

// Parse decodes and validates a single .hostlier YAML document without template expressions.
func Parse(data []byte) (map[string]any, error) {
	return ParseDocument(data, false)
}

// ParseDocument decodes a single .hostlier YAML document and rejects local-only features.
func ParseDocument(data []byte, allowTemplates bool) (map[string]any, error) {
	if len(data) > MaxDocument {
		return nil, errors.New("bundle exceeds Hostlier's 1 MiB configuration limit")
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var document yaml.Node
	if err := decoder.Decode(&document); err != nil {
		return nil, errors.New("invalid bundled .hostlier YAML")
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, errors.New("exactly one .hostlier document is required")
	}
	if HasAlias(&document) {
		return nil, errors.New("YAML aliases are not allowed in cloud bundles")
	}
	var spec map[string]any
	if err := document.Decode(&spec); err != nil || spec == nil {
		return nil, errors.New("bundle must contain a project mapping")
	}
	if err := RejectLocal(spec, allowTemplates); err != nil {
		return nil, err
	}
	return spec, nil
}

// HasAlias reports whether node or any descendant contains a YAML alias node.
func HasAlias(node *yaml.Node) bool {
	if node.Kind == yaml.AliasNode {
		return true
	}
	for _, child := range node.Content {
		if HasAlias(child) {
			return true
		}
	}
	return false
}

// RejectLocal refuses local build sources, file-backed configs, and package hooks.
func RejectLocal(spec map[string]any, allowTemplates bool) error {
	if spec["package"] != nil || spec["packages"] != nil {
		return errors.New("local project package hooks are unsupported")
	}
	if rawSource, exists := spec["source"]; exists && rawSource != nil {
		if templated, ok := rawSource.(string); ok && allowTemplates && strings.Contains(templated, "${{") {
			// Re-validated after template expansion in createProject.
		} else if source, ok := rawSource.(map[string]any); ok {
			validWorkflowCron := spec["kind"] == "cron" && source["workflow"] != nil && source["image"] == nil && source["container"] == nil && source["harnest"] == nil
			if !validWorkflowCron && (source["container"] != nil || source["harnest"] != nil || source["image"] == nil) {
				return errors.New("cloud bundles require a container image or cron workflow source")
			}
		} else {
			return errors.New("cloud bundles require a container image or cron workflow source")
		}
	}
	if configs, ok := spec["configs"].(map[string]any); ok {
		for _, value := range configs {
			if file, ok := value.(map[string]any); ok && file["file"] != nil {
				return errors.New("file-backed managed configs are unsupported")
			}
		}
	}
	if sidecars, ok := spec["sidecars"].(map[string]any); ok {
		for _, value := range sidecars {
			if templated, ok := value.(string); ok && allowTemplates && strings.Contains(templated, "${{") {
				continue
			}
			member, ok := value.(map[string]any)
			if !ok {
				return errors.New("invalid sidecar")
			}
			if err := RejectLocal(member, allowTemplates); err != nil {
				return err
			}
		}
	}
	return nil
}

// Render encodes a project mapping into YAML within Hostlier's document size limit.
func Render(spec map[string]any) ([]byte, error) {
	data, err := yaml.Marshal(spec)
	if err != nil {
		return nil, err
	}
	if len(data) > MaxDocument {
		return nil, errors.New("rendered project exceeds Hostlier's configuration limit")
	}
	return data, nil
}

// Clone deep-copies a resolved project mapping through canonical YAML round-trip.
func Clone(spec map[string]any) (map[string]any, error) {
	data, err := Render(spec)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// CloneTemplate deep-copies a template project mapping while permitting template expressions.
func CloneTemplate(spec map[string]any) (map[string]any, error) {
	data, err := Render(spec)
	if err != nil {
		return nil, err
	}
	return ParseDocument(data, true)
}

// LowerStoredReferences converts secret:// references to plain controller secret names.
func LowerStoredReferences(spec map[string]any, allowNormalized bool) error {
	if bindings, exists := spec["secrets"]; exists {
		secrets, ok := bindings.(map[string]any)
		if !ok {
			return errors.New("invalid stored secret bindings")
		}
		for key, raw := range secrets {
			value, ok := raw.(string)
			if !ok {
				return errors.New("invalid stored secret binding")
			}
			if strings.HasPrefix(value, "secret://") {
				value = strings.TrimPrefix(value, "secret://")
			} else if !allowNormalized {
				return errors.New("cloud bundles require explicit stored secret references")
			}
			if !EnvName.MatchString(key) || !StoredSecretName.MatchString(value) {
				return errors.New("invalid stored secret binding")
			}
			secrets[key] = value
		}
	}
	if raw, exists := spec["sidecars"]; exists {
		sidecars, ok := raw.(map[string]any)
		if !ok {
			return errors.New("invalid sidecar bindings")
		}
		for _, raw := range sidecars {
			member, ok := raw.(map[string]any)
			if !ok {
				return errors.New("invalid sidecar bindings")
			}
			if err := LowerStoredReferences(member, allowNormalized); err != nil {
				return err
			}
		}
	}
	return nil
}

// NormalizeCron canonicalizes cron defaults so rendered specs match controller snapshots.
func NormalizeCron(spec map[string]any) {
	normalizeWorkflow := func(raw any) {
		wf, ok := raw.(map[string]any)
		if !ok {
			return
		}
		if wf["input"] == nil {
			wf["input"] = map[string]any{}
		}
	}
	normalize := func(schedule map[string]any) {
		if value, ok := schedule["schedule"].(string); ok {
			schedule["schedule"] = strings.TrimSpace(value)
			if schedule["timeZone"] == nil || schedule["timeZone"] == "" {
				schedule["timeZone"] = "Etc/UTC"
			}
			if args, ok := schedule["args"].([]any); ok && len(args) == 0 {
				delete(schedule, "args")
			}
		}
		normalizeWorkflow(schedule["workflow"])
	}
	if spec["kind"] == "cron" {
		normalize(spec)
		if spec["port"] == nil {
			spec["port"] = 0
		}
		if env, ok := spec["env"].(map[string]any); ok && len(env) == 0 {
			delete(spec, "env")
		}
		if source, ok := spec["source"].(map[string]any); ok {
			normalizeWorkflow(source["workflow"])
		}
	}
	if jobs, ok := spec["cron"].(map[string]any); ok {
		for _, value := range jobs {
			if schedule, ok := value.(map[string]any); ok {
				normalize(schedule)
			}
		}
	}
}
