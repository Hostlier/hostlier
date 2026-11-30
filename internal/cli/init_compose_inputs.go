package cli

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/compose-spec/compose-go/v2/override"
	"gopkg.in/yaml.v3"
)

// composeInitOptions carries explicit local inputs without consulting ambient Compose variables.
type composeInitOptions struct {
	Files, Profiles                 []string
	Service, BindRoot, Architecture string
}

// initFlagValues preserves supplied order and supports sessions constructed without parser metadata.
func (s *session) initFlagValues(key string) []string {
	// Repeated CLI values remain separate even when paths contain commas or spaces.
	if values := s.parsed.repeated[key]; len(values) > 0 {
		return values
	}
	// Ordinary programmatic callers may supply one value through the existing flag map.
	if value := s.flags[key]; value != "" {
		return []string{value}
	}
	return nil
}

// initComposeFiles adds a conventional override only when no explicit file list was selected.
func (s *session) initComposeFiles(root string) ([]string, error) {
	// Explicit file lists use exactly their supplied merge order.
	if files := s.initFlagValues("compose"); len(files) > 0 {
		return files, nil
	}
	base, err := initComposePath(root, "")
	// An ordinary source workspace has no Compose input.
	if err != nil || base == "" {
		return nil, err
	}
	files := []string{base}
	// Multiple conventional overrides require an explicit ordered file list.
	for _, name := range []string{"compose.override.yaml", "compose.override.yml", "docker-compose.override.yaml", "docker-compose.override.yml"} {
		// Missing files do not create implicit overrides.
		if initFileExists(filepath.Join(root, name)) {
			files = append(files, filepath.Join(root, name))
		}
	}
	// Do not silently choose between competing conventional override names.
	if len(files) > 2 {
		return nil, fmt.Errorf("Multiple Compose overrides found; pass --compose FILE for each file in merge order")
	}
	return files, nil
}

// readComposeInputs uses upstream Compose merge and uniqueness rules over bounded, already expanded YAML.
func readComposeInputs(root string, files []string) (map[string]*yaml.Node, error) {
	// Limit aggregate work independently of individual file size and YAML expansion limits.
	if len(files) == 0 || len(files) > 16 {
		return nil, fmt.Errorf("Compose conversion requires 1 to 16 input files")
	}
	merged := map[string]any{}
	// Every relative resource path later resolves beside the first file, as Compose specifies.
	for _, file := range files {
		document, err := readComposeDocument(root, file)
		// Never continue with a partially parsed override.
		if err != nil {
			return nil, err
		}
		incoming, err := composeMergeInput(document, merged, nil)
		// Reset and replacement tags must name unambiguous mapping fields.
		if err != nil {
			return nil, err
		}
		merged, err = override.Merge(merged, incoming)
		// Library diagnostics can include source values; return only the failed operation.
		if err != nil {
			return nil, fmt.Errorf("Invalid Compose override field types")
		}
		merged, err = override.EnforceUnicity(merged)
		// Volume targets, environment names and published-port tuples use Compose's exact uniqueness rules.
		if err != nil {
			return nil, fmt.Errorf("Invalid Compose override resource entries")
		}
	}
	return composeMergedDocument(merged)
}

// composeMergedDocument revalidates merged size, depth and project metadata before field conversion.
func composeMergedDocument(merged map[string]any) (map[string]*yaml.Node, error) {
	var result yaml.Node
	// Re-enter the bounded node representation used by all field converters.
	if err := result.Encode(merged); err != nil {
		return nil, fmt.Errorf("Cannot encode merged Compose configuration")
	}
	expanded, err := expandComposeYAML(&result)
	// The final graph must fit the same limits as a single document.
	if err != nil {
		return nil, err
	}
	document, err := composeMapping(expanded, "document", nil)
	// Validate effective metadata after reset and override tags have been applied.
	if err == nil {
		err = validateComposeProjectName(document["name"])
	}
	return document, err
}

// composeMergeInput processes reset and replace tags before handing ordinary values to upstream merge logic.
func composeMergeInput(fields map[string]*yaml.Node, base map[string]any, path []string) (map[string]any, error) {
	result := map[string]any{}
	// Paths identify mapping fields only; source values never enter diagnostic strings.
	for key, node := range fields {
		at := append(append([]string{}, path...), key)
		// Both explicit tags discard an inherited value at exactly this path.
		if node.Tag == "!reset" || node.Tag == "!override" {
			if err := removeComposeMergePath(base, at); err != nil {
				return nil, err
			}
		}
		// Reset removes the declaration itself so ordinary field defaults apply.
		if node.Tag == "!reset" {
			continue
		}
		value, err := composeMergeValue(node, base, at)
		// Invalid tagged values must not produce a partial merge.
		if err != nil {
			return nil, err
		}
		result[key] = value
	}
	return result, nil
}

// composeMergeValue decodes public structure while retaining quoted scalar types.
func composeMergeValue(node *yaml.Node, base map[string]any, path []string) (any, error) {
	// Mapping descendants may carry their own reset or replacement tags.
	if node.Kind == yaml.MappingNode {
		fields, err := composeMapping(node, "override mapping", nil)
		// Invalid keys cannot be silently normalized by a general YAML decoder.
		if err != nil {
			return nil, err
		}
		return composeMergeInput(fields, base, path)
	}
	// Sequence-item reset tags have no portable mapping-key target.
	if err := composeSequenceTags(node); err != nil {
		return nil, err
	}
	copy := *node
	// A replacement marker affects merging, not the underlying YAML scalar or sequence type.
	if copy.Tag == "!override" {
		copy.Tag = ""
	}
	var value any
	// Decoding has no shell, filesystem or environment lookup behavior.
	if err := copy.Decode(&value); err != nil {
		return nil, fmt.Errorf("Invalid Compose override value")
	}
	return value, nil
}

// removeComposeMergePath deletes only the inherited field named by an explicit YAML tag.
func removeComposeMergePath(base map[string]any, path []string) error {
	// Traverse only explicit mapping fields; special list forms can be normalized without reading values externally.
	for _, key := range path[:len(path)-1] {
		value, exists := base[key]
		if !exists {
			return nil
		}
		next, ok := value.(map[string]any)
		if !ok {
			var err error
			next, err = composeMergeParent(key, value)
			if err != nil {
				return err
			}
			base[key] = next
		}
		base = next
	}
	delete(base, path[len(path)-1])
	return nil
}

// composeMergeParent makes map-like Compose shorthand addressable by nested reset tags.
func composeMergeParent(key string, value any) (map[string]any, error) {
	result := map[string]any{}
	// Null declarations have no inherited children.
	if value == nil {
		return result, nil
	}
	// Build shorthand identifies a context with no other inherited options.
	if key == "build" {
		if text, ok := value.(string); ok {
			result["context"] = text
			return result, nil
		}
	}
	sequence, ok := value.([]any)
	if !ok || (key != "environment" && key != "networks" && key != "depends_on") {
		return nil, fmt.Errorf("Compose reset or override requires a mapping field")
	}
	return composeMergeNamedSequence(key, sequence)
}

// composeMergeNamedSequence translates named shorthand entries into addressable mapping fields.
func composeMergeNamedSequence(key string, sequence []any) (map[string]any, error) {
	result := map[string]any{}
	// These shorthand lists identify named map entries rather than positional resources.
	for _, item := range sequence {
		text, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("Invalid Compose reset or override parent")
		}
		name, value, assigned := strings.Cut(text, "=")
		var entry any
		if key == "environment" && assigned {
			entry = value
		}
		if key == "depends_on" {
			entry = map[string]any{"condition": "service_started", "required": true}
		}
		result[name] = entry
	}
	return result, nil
}

// composeSequenceTags rejects reset markers on positional entries rather than silently discarding them.
func composeSequenceTags(node *yaml.Node) error {
	// A top-level marker has already been handled by its containing mapping.
	for _, child := range node.Content {
		if child.Tag == "!reset" || child.Tag == "!override" {
			return fmt.Errorf("Compose reset and override tags must target mapping fields, not sequence entries")
		}
		if err := composeSequenceTags(child); err != nil {
			return err
		}
	}
	return nil
}

// composeProjectDirectory resolves all relative project resources against the first Compose file.
func composeProjectDirectory(root, file string) string {
	// Authored relative file selections are relative to the chosen project directory.
	if !filepath.IsAbs(file) {
		file = filepath.Join(root, file)
	}
	return filepath.Dir(file)
}

// validateComposeControls rejects ignored flags and validates the explicit server filesystem root.
func (s *session) validateComposeControls() error {
	selected := s.flags["compose"] != "" || s.flags["profile"] != "" || s.flags["bind-root"] != ""
	// Explicit image and build selections have no Compose file merge context.
	if selected && (s.flags["image"] != "" || s.flags["context"] != "") {
		return fmt.Errorf("Compose options cannot be combined with --image or --context")
	}
	// Validate supplied roots even if every active mount happens to be absolute.
	if root := s.flags["bind-root"]; root != "" && (!composeMountTarget(root) || strings.ContainsAny(root, "$\\\x00~")) {
		return fmt.Errorf("--bind-root must be a normalized absolute Linux server directory")
	}
	return nil
}
