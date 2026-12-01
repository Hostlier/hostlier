package cli

import (
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"hostlier/internal/client"
	"hostlier/internal/config"
	"hostlier/internal/model"
)

// importedSecretEntry describes one converted env-file entry without exposing its plaintext value.
type importedSecretEntry struct {
	Env      string `json:"env"`
	Name     string `json:"name"`
	Binding  string `json:"binding"`
	Revision string `json:"revision,omitempty"`
}

// secretImportPlan holds validated entries ready for preview or encrypted upload.
type secretImportPlan struct {
	entries []secretImportCandidate
	skipped []string
}

type secretImportCandidate struct {
	env   string
	name  string
	value string
}

// localSecret runs offline dry-run previews locally and routes live secret commands to the controller.
func (s *session) localSecret() error {
	// Dry-run env import validates locally without requiring a controller connection.
	if s.sub == "import" && s.flags["dry-run"] != "" {
		return s.secretImport()
	}
	return s.remoteCommand()
}

// secretImport converts a .env file into encrypted Hostlier secrets scoped to a swarm, app, or global scope.
func (s *session) secretImport() error {
	swarm, app := strings.TrimSpace(s.flags["swarm"]), strings.TrimSpace(s.flags["app"])
	// Keep swarm scope and single-app ownership mutually exclusive.
	if swarm != "" && app != "" {
		return model.Err("ARGUMENTS", "Use either --swarm or --app with secret import, not both")
	}
	path, err := s.resolveSecretImportPath()
	// Reject ambiguous or missing env-file arguments before reading disk.
	if err != nil {
		return err
	}
	plan, err := buildSecretImportPlan(path, s.secretImportPrefix(swarm))
	// Reject invalid env syntax, colliding names, or empty files before uploading anything.
	if err != nil {
		return err
	}
	if s.flags["dry-run"] != "" {
		return s.printSecretImportResult(swarm, app, true, plan.skipped, dryRunSecretEntries(plan.entries))
	}
	return s.uploadSecretImportPlan(swarm, app, plan)
}

// resolveSecretImportPath accepts either --file PATH or a single positional FILE argument.
func (s *session) resolveSecretImportPath() (string, error) {
	fileFlag := strings.TrimSpace(s.flags["file"])
	// Reject providing both positional and --file paths to prevent ambiguity.
	if fileFlag != "" && len(s.parsed.args) > 2 {
		return "", model.Err("ARGUMENTS", "Usage: secret import [FILE] [--file FILE] [--swarm SWARM] [--prefix PREFIX] [--dry-run]")
	}
	raw := fileFlag
	if raw == "" {
		if len(s.parsed.args) != 3 {
			return "", model.Err("ARGUMENTS", "Specify an env file: hostlier secret import .env --swarm SWARM")
		}
		raw = s.parsed.args[2]
	}
	// Resolve relative env-file paths from the CLI working directory.
	if !filepath.IsAbs(raw) {
		raw = filepath.Join(s.cwd, raw)
	}
	return raw, nil
}

// secretImportPrefix defaults to "<swarm>-" when importing into a swarm unless --prefix overrides it.
func (s *session) secretImportPrefix(swarm string) string {
	if prefix, explicit := s.flags["prefix"]; explicit {
		return prefix
	}
	if swarm != "" {
		return swarm + "-"
	}
	return ""
}

// buildSecretImportPlan parses the env file, derives valid Hostlier secret names, and rejects collisions.
func buildSecretImportPlan(path, prefix string) (secretImportPlan, error) {
	raw, err := config.ParseDotEnvFile(path)
	if err != nil {
		return secretImportPlan{}, err
	}
	var plan secretImportPlan
	seen := map[string]string{}
	// Sort env keys so secret naming, collision checks, and output stay deterministic.
	for _, key := range slices.Sorted(maps.Keys(raw)) {
		val := raw[key]
		if val == "" {
			plan.skipped = append(plan.skipped, key)
			continue
		}
		name, err := config.EnvKeyToSecretName(key, prefix)
		if err != nil {
			return secretImportPlan{}, err
		}
		if prior, dup := seen[name]; dup {
			return secretImportPlan{}, model.Err("INVALID_SECRET", "Env keys "+prior+" and "+key+" both map to secret "+name)
		}
		seen[name] = key
		plan.entries = append(plan.entries, secretImportCandidate{env: key, name: name, value: val})
	}
	if len(plan.entries) == 0 {
		return secretImportPlan{}, model.Err("INPUT", "Env file contains no non-empty values to import")
	}
	return plan, nil
}

// dryRunSecretEntries builds the safe preview entries without contacting the controller.
func dryRunSecretEntries(candidates []secretImportCandidate) []importedSecretEntry {
	out := make([]importedSecretEntry, 0, len(candidates))
	for _, item := range candidates {
		out = append(out, importedSecretEntry{Env: item.env, Name: item.name, Binding: "secret://" + item.name})
	}
	return out
}

// uploadSecretImportPlan sends each validated entry through the encrypted controller secret API.
func (s *session) uploadSecretImportPlan(swarm, app string, plan secretImportPlan) error {
	imported := make([]importedSecretEntry, 0, len(plan.entries))
	for _, item := range plan.entries {
		body := map[string]any{"value": item.value, "requestId": client.RequestID()}
		if swarm != "" {
			body["swarm"] = swarm
		}
		if app != "" {
			body["owner"] = app
		}
		var meta struct {
			Revision string `json:"revision"`
		}
		if err := s.request("PUT", "/v1/secrets/"+url.PathEscape(item.name), body, &meta); err != nil {
			return err
		}
		imported = append(imported, importedSecretEntry{
			Env: item.env, Name: item.name, Binding: "secret://" + item.name, Revision: meta.Revision,
		})
	}
	return s.printSecretImportResult(swarm, app, false, plan.skipped, imported)
}

// printSecretImportResult outputs non-sensitive import metadata and ready-to-use .hostlier bindings.
func (s *session) printSecretImportResult(swarm, app string, dryRun bool, skipped []string, entries []importedSecretEntry) error {
	bindings := make(map[string]string, len(entries))
	for _, item := range entries {
		bindings[item.Env] = item.Binding
	}
	result := map[string]any{
		"dryRun":   dryRun,
		"secrets":  entries,
		"bindings": bindings,
	}
	if swarm != "" {
		result["swarm"] = swarm
	}
	if app != "" {
		result["owner"] = app
	}
	if len(skipped) > 0 {
		result["skipped"] = skipped
	}
	return s.print(result)
}
