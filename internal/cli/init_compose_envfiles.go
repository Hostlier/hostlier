package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/compose-spec/compose-go/v2/dotenv"
	"gopkg.in/yaml.v3"
)

// composeEnvironmentFiles merges explicit env_file destinations before inline environment overrides.
func composeEnvironmentFiles(root, filename string, fields map[string]*yaml.Node) error {
	node := fields["env_file"]
	// No implicit .env file or shell environment is consulted.
	if node == nil {
		return nil
	}
	files := []*yaml.Node{node}
	// Both a single path and an ordered list use the same precedence rules.
	if node.Kind == yaml.SequenceNode {
		files = node.Content
	}
	// Bound work independently of each file's individual byte limit.
	if len(files) > 16 {
		return fmt.Errorf("Compose env_file accepts at most 16 files per service")
	}
	document, err := composeLocalPath(root, filename)
	// All files in a merged project resolve relative to the first Compose file.
	if err != nil {
		return err
	}
	values := map[string]string{}
	// Later files replace earlier values; only destination names and safe literals leave conversion.
	for _, file := range files {
		if err := composeReadEnvironmentFile(root, filepath.Dir(document), file, values); err != nil { // Required inputs cannot be silently skipped.
			return err
		}
	}
	inline, err := composeEnvironmentEntries(fields["environment"])
	// Inline empty and unset declarations still override file values.
	if err != nil {
		return err
	}
	for key, value := range inline { // Inline declarations always have the highest precedence.
		values[key] = value
	}
	var environment yaml.Node
	// Existing environment conversion owns the privacy boundary and secret reference names.
	if err := environment.Encode(values); err != nil {
		return fmt.Errorf("Cannot normalize Compose environment destinations")
	}
	fields["environment"] = &environment
	return nil
}

// composeEnvFile describes a declared file without exposing its contents in error messages.
type composeEnvFile struct {
	path     string
	required bool
	raw      bool
}

// composeEnvFileSettings supports Compose path, required and raw-format declarations.
func composeEnvFileSettings(node *yaml.Node) (composeEnvFile, error) {
	file := composeEnvFile{required: true}
	// Scalar shorthand selects a required dotenv file.
	if node.Kind == yaml.ScalarNode && node.Tag == "!!str" {
		file.path = node.Value
		return file, nil
	}
	fields, err := composeMapping(node, "env_file", []string{"path", "required", "format"})
	// Unknown options cannot change how credentials are read without review.
	if err != nil {
		return file, err
	}
	name := fields["path"]
	if name == nil || name.Kind != yaml.ScalarNode || name.Tag != "!!str" { // Structured paths never select files.
		return file, fmt.Errorf("Compose env_file requires a literal path")
	}
	file.path = name.Value
	err = composeEnvFileOptions(fields, &file)
	return file, err
}

// composeEnvFileOptions validates optional-file and raw-format policies without echoing input bytes.
func composeEnvFileOptions(fields map[string]*yaml.Node, file *composeEnvFile) error {
	// The optional-file flag must be an actual YAML boolean.
	if required := fields["required"]; required != nil {
		if required.Tag != "!!bool" || required.Decode(&file.required) != nil { // Accept YAML boolean spelling through its typed decoder.
			return fmt.Errorf("Compose env_file required must be boolean")
		}
	}
	// Raw preserves literal quotes and dollars without dotenv interpolation.
	if format := fields["format"]; format != nil {
		if format.Tag != "!!str" || format.Value != "raw" { // Only the standard raw format has implemented semantics.
			return fmt.Errorf("Compose env_file supports format: raw only")
		}
		file.raw = true
	}
	return nil
}

// composeReadEnvironmentFile confines explicit paths and never imports the agent's process environment.
func composeReadEnvironmentFile(root, base string, node *yaml.Node, values map[string]string) error {
	file, err := composeEnvFileSettings(node)
	// Invalid declarations must fail before even a filesystem existence check.
	if err != nil {
		return err
	}
	path, err := composeEnvironmentPath(root, base, file)
	// A genuinely absent optional file contributes no destinations.
	if err != nil || path == "" {
		return err
	}
	data, err := composeReadFile(path)
	// Devices, symlink escapes and oversized files never reach the dotenv parser.
	if err != nil {
		return fmt.Errorf("Compose env_file must be a readable regular file of at most 1 MiB")
	}
	parsed, err := composeParseEnvFile(data, file.raw, values)
	// Dotenv errors may include credential bytes, so preserve only the operation.
	if err != nil {
		return fmt.Errorf("Invalid Compose env_file syntax")
	}
	for key, value := range parsed { // Values stay transient until ordinary environment conversion discards private literals.
		values[key] = value
	}
	return nil
}

// composeEnvironmentPath checks lexical and symlink containment before reading a credential-bearing file.
func composeEnvironmentPath(root, base string, file composeEnvFile) (string, error) {
	// Interpolated or remote paths could acquire unrelated local credentials.
	if file.path == "" || strings.ContainsAny(file.path, "$\x00") || strings.Contains(file.path, "://") {
		return "", fmt.Errorf("Compose env_file paths must be literal local paths")
	}
	candidate := file.path
	if !filepath.IsAbs(candidate) { // Relative env files belong to the first Compose file's directory.
		candidate = filepath.Join(base, candidate)
	}
	inside, err := filepath.Rel(root, candidate)
	if err != nil || inside == ".." || strings.HasPrefix(inside, ".."+string(filepath.Separator)) { // Optional files cannot bypass project containment.
		return "", fmt.Errorf("Compose env_file must stay inside the project directory")
	}
	_, err = os.Lstat(candidate)
	if os.IsNotExist(err) && !file.required { // A dangling symlink is not treated as a missing optional declaration.
		return "", nil
	}
	return composeLocalPath(root, candidate)
}

// composeParseEnvFile preserves Compose syntax while replacing unknown ambient values with unresolved markers.
func composeParseEnvFile(data []byte, raw bool, previous map[string]string) (map[string]string, error) {
	// Raw file values deliberately do not strip quotes or expand dollar expressions.
	if raw {
		return composeRawEnvFile(data)
	}
	// Lookup is explicit and cannot read os.Environ or execute command substitutions.
	return dotenv.ParseWithLookup(bytes.NewReader(data), func(key string) (string, bool) {
		if value, ok := previous[key]; ok { // Previously declared file values remain available to later dotenv references.
			return value, true
		}
		return "\x00hostlier-unresolved", true
	})
}

// composeRawEnvFile reads literal key/value records without interpreting shell or dotenv expressions.
func composeRawEnvFile(data []byte) (map[string]string, error) {
	values := map[string]string{}
	// Input bytes are already bounded; line splitting cannot read additional files or environment values.
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") { // Only whole-line comments are special in raw format.
			continue
		}
		key, value, assigned := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !composeEnvNames.MatchString(key) { // Portable destinations are required independently of the value format.
			return nil, fmt.Errorf("Invalid Compose environment name")
		}
		if !assigned { // Inherited ambient values remain explicit secret setup work.
			value = "\x00hostlier-unresolved"
		}
		values[key] = value
	}
	return values, nil
}
