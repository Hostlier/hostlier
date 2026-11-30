package cli

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
	"hostlier/internal/config"
	"hostlier/internal/model"
)

// initWorkload serializes manifest edits with package enrollment and uses the existing atomic writer.
func (s *session) initWorkload(root string) error {
	// Fresh scaffolds use exclusive creation and have no shared manifest to lock.
	if s.flags["add"] == "" {
		return s.initWorkloadCreate(root, s.flags["kind"])
	}
	lock, err := lockProjectDirectory(root)
	// Directory locks remain stable while manifests are atomically renamed.
	if err != nil {
		return err
	}
	defer lock.Close()
	return s.initWorkloadAddition(root)
}

// initWorkloadCreate publishes a new workload manifest or a separate sidecar member file.
func (s *session) initWorkloadCreate(root, kind string) error {
	project, err := s.scaffoldInitProject(root, kind)
	// Incomplete selections must not create a partial deployment file.
	if err != nil {
		return err
	}
	// Use deployment's structural validators without building or fetching sources.
	if err := config.ValidateInput(project); err != nil {
		return err
	}
	document, err := initProjectYAML(project, root)
	// Serialize only a validated, complete workload.
	if err != nil {
		return err
	}
	filename := ".hostlier"
	// Member files are consumed by sidecar attach and can live beside the primary manifest.
	if kind == "sidecar" {
		filename = ".hostlier." + project.Name
	}
	path := filepath.Join(root, filename)
	files := map[string]string{path: document}
	// Preview and execution must report the same existing-file conflicts.
	if _, err := planInitSetup(root, files, nil); err != nil {
		return err
	}
	// Fresh manifests contain only the explicitly supplied scaffold settings.
	if s.flags["dry-run"] != "" {
		return s.print(map[string]any{"kind": kind, "files": files, "dryRun": true})
	}
	// Exclusive creation preserves files that appear after preflight.
	if err := writeInitSetup(root, files, nil); err != nil {
		return err
	}
	return s.print(map[string]any{"kind": kind, "created": []string{path}})
}

// initWorkloadAddition validates a complete candidate before authorizing one snapshot replacement.
func (s *session) initWorkloadAddition(root string) error {
	path := filepath.Join(root, ".hostlier")
	original, err := readInitFile(path)
	// An attachment never invents a parent application.
	if os.IsNotExist(err) {
		return fmt.Errorf("--add requires an existing .hostlier in the selected directory")
	}
	// Unsafe or unreadable files are not treated as an empty manifest.
	if err != nil {
		return err
	}
	mode, name := s.flags["add"], s.flags["name"]
	section, value, err := s.scaffoldInitAddition(root, mode)
	// The selected member has no authority over its siblings or parent settings.
	if err != nil {
		return err
	}
	document, err := addInitWorkloadYAML(original, section, name, value)
	// Duplicate entries and malformed namespace maps are never overwritten.
	if err != nil {
		return err
	}
	// Validate topology, schedules and ports together before any filesystem mutation.
	if err := validateInitWorkloadDocument(document, mode); err != nil {
		return err
	}
	return s.finishWorkloadAddition(root, original, document, section, value)
}

// scaffoldInitAddition returns only the new named entry's fields for merge and preview.
func (s *session) scaffoldInitAddition(root, mode string) (string, any, error) {
	// Attached cron deliberately has no independently selected image or context.
	if mode == "cron" {
		job, err := s.scaffoldInitCron()
		return "cron", job, err
	}
	project, err := s.scaffoldInitProject(root, "sidecar")
	// Member flags must be complete before serializing the candidate.
	if err != nil {
		return "", nil, err
	}
	document, err := initProjectYAML(project, root)
	// Reuse source-path cleanup without serializing any authored parent settings.
	if err != nil {
		return "", nil, err
	}
	var member map[string]any
	// The generated YAML is a typed project, not an arbitrary authored mapping.
	if err := yaml.Unmarshal([]byte(document), &member); err != nil {
		return "", nil, err
	}
	delete(member, "name")
	delete(member, "version")
	return "sidecars", member, nil
}

// validateInitWorkloadDocument lowers secret sources in memory without reading their environment.
func validateInitWorkloadDocument(document []byte, mode string) error {
	input, err := config.DecodeProjectSources(document, "")
	// The syntax tree used for output remains untouched by validation normalization.
	if err != nil {
		return err
	}
	check := input.Project
	// Independent cron and memory projects cannot own attached workloads.
	if check.Kind != "" {
		return fmt.Errorf("--add %s requires an application .hostlier", mode)
	}
	// V1 applications can receive cron. Sidecars need the v2 workload schema.
	if mode == "sidecar" && check.Version != 2 {
		return fmt.Errorf("--add sidecar requires a version 2 application .hostlier")
	}
	// Preserve the same pending-consent state accepted by package initialization.
	if minionInitPending(check) {
		check.Fused = nil
	}
	// Validate mount declarations without reading the locally managed config files.
	if err := placeholderInitConfigFiles(&check); err != nil {
		return err
	}
	return config.ValidateInput(check)
}

// placeholderInitConfigFiles preserves authored file sources in YAML and validates their mounts in memory.
func placeholderInitConfigFiles(p *model.Project) error {
	for name, file := range p.Configs { // Controller validation expects prepared content instead of a project-local path.
		if file.File == "" { // Inline and encrypted sources already use the controller format.
			continue
		}
		if !filepath.IsLocal(file.File) || file.Content != "" || file.Secret != "" { // A file source must be project-relative and exclusive.
			return fmt.Errorf("Use one project-relative managed config source for %s", name)
		}
		file.File = ""
		p.Configs[name] = file
	}
	for name, member := range p.Sidecars { // Sidecars share the parent's project-relative config boundary.
		if err := placeholderInitConfigFiles(&member); err != nil { // An invalid member source invalidates the new manifest.
			return err
		}
		p.Sidecars[name] = member
	}
	return nil
}

// finishWorkloadAddition previews only new data or atomically publishes the complete candidate.
func (s *session) finishWorkloadAddition(root string, original, document []byte, section string, value any) error {
	path := filepath.Join(root, ".hostlier")
	mode, name := s.flags["add"], s.flags["name"]
	files, originals := map[string]string{path: string(document)}, map[string]string{path: string(original)}
	// Even previews reject stale snapshots and redirected paths.
	if _, err := planInitSetup(root, files, originals); err != nil {
		return err
	}
	// Previews share all validation with writes while leaving the file unchanged.
	if s.flags["dry-run"] != "" {
		// Preview only the new declaration; existing manifests can contain literal credentials.
		addition, err := yaml.Marshal(map[string]any{section: map[string]any{name: value}})
		// Only a complete addition can be displayed as a proposed change.
		if err != nil {
			return err
		}
		return s.print(map[string]any{"file": path, "additions": string(addition), "dryRun": true})
	}
	// The shared writer preserves permissions and rechecks bytes before replacement.
	if err := writeInitSetup(root, files, originals); err != nil {
		return err
	}
	return s.print(map[string]any{"added": mode, "name": name, "updated": []string{path}})
}

// addInitWorkloadYAML retains comments, scalar styles, ordering and every existing declaration.
func addInitWorkloadYAML(original []byte, section, name string, value any) ([]byte, error) {
	var doc, entry yaml.Node
	// Reject multiple documents, aliases and oversized input before editing the syntax tree.
	if err := config.DecodeYAML(original, &doc); err != nil {
		return nil, err
	}
	// A scalar or sequence cannot host a named workload namespace.
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("Expected a .hostlier mapping")
	}
	entries, _, err := mappingField(doc.Content[0], section)
	// Null or scalar namespaces must be fixed explicitly rather than replaced.
	if err != nil {
		return nil, err
	}
	// Encode the isolated addition without normalizing unrelated authored fields.
	if err := entry.Encode(value); err != nil {
		return nil, err
	}
	// Existing names remain owned by the user, including when their values match.
	if _, added := ensureField(entries, name, &entry); !added {
		return nil, fmt.Errorf("Refusing to overwrite existing %s entry %q", section, name)
	}
	return encodePackageYAML(&doc)
}
