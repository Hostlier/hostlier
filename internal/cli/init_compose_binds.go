package cli

import (
	"crypto/sha256"
	"fmt"
	"path"
	"strings"

	"gopkg.in/yaml.v3"
	"hostlier/internal/model"
)

// composeServerBinds separates server filesystem declarations from managed named volumes.
func composeServerBinds(node *yaml.Node, root string) (map[string]model.BindMount, *yaml.Node, error) {
	binds := map[string]model.BindMount{}
	// An absent mount list retains its existing no-storage meaning.
	if node == nil {
		return binds, nil, nil
	}
	if node.Kind != yaml.SequenceNode || len(node.Content) > 128 { // Every mount has one explicit source and target.
		return nil, nil, fmt.Errorf("Compose volumes must be a bounded mount list")
	}
	named := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	// Bind parsing never stats the local source, which may exist only on the server.
	for _, item := range node.Content {
		bind, found, err := composeBindDeclaration(item)
		if err != nil { // Unsupported propagation or labeling must not disappear during conversion.
			return nil, nil, err
		}
		if !found { // The existing managed-volume translator retains ownership validation.
			named.Content = append(named.Content, item)
			continue
		}
		bind.Source, err = composeBindSource(bind.Source, root)
		if err != nil { // Relative paths need an explicit server root rather than a laptop-directory guess.
			return nil, nil, err
		}
		sum := sha256.Sum256([]byte(bind.Mount))
		binds[fmt.Sprintf("bind-%x", sum[:8])] = bind
	}
	return binds, named, nil
}

// composeBindDeclaration recognizes Compose short syntax without confusing named storage with host directories.
func composeBindDeclaration(node *yaml.Node) (model.BindMount, bool, error) {
	// Long syntax declares the mount type explicitly.
	if node.Kind == yaml.MappingNode {
		return composeLongBind(node)
	}
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" { // Other mount errors remain the named-volume parser's responsibility.
		return model.BindMount{}, false, nil
	}
	parts := strings.Split(node.Value, ":")
	if len(parts) < 2 || !composeBindPath(parts[0]) { // Plain source identities select named volumes.
		return model.BindMount{}, false, nil
	}
	bind := model.BindMount{Source: parts[0], Mount: parts[1]}
	if len(parts) > 3 { // Windows and ambiguous multi-colon paths do not identify Linux server paths.
		return bind, true, fmt.Errorf("Compose bind mounts require Linux source:target[:ro|rw] syntax")
	}
	if len(parts) == 3 { // Explicit read-only intent survives both runtimes.
		if parts[2] != "ro" && parts[2] != "rw" {
			return bind, true, fmt.Errorf("Compose bind modes support ro or rw; propagation and SELinux flags need explicit support")
		}
		bind.ReadOnly = parts[2] == "ro"
	}
	return bind, true, nil
}

// composeBindPath distinguishes host paths from volume names without filesystem access.
func composeBindPath(source string) bool {
	return strings.HasPrefix(source, "/") || strings.HasPrefix(source, ".") || strings.HasPrefix(source, "~")
}

// composeLongBind retains explicit read-only mode and the default private propagation contract.
func composeLongBind(node *yaml.Node) (model.BindMount, bool, error) {
	fields, err := composeMapping(node, "volume mount", nil)
	if err != nil { // Invalid keys cannot select a fallback mount type.
		return model.BindMount{}, false, err
	}
	if fields["type"] == nil || fields["type"].Value != "bind" { // Managed volumes keep their own stricter schema.
		return model.BindMount{}, false, nil
	}
	fields, err = composeMapping(node, "bind mount", []string{"type", "source", "target", "read_only", "bind"})
	if err != nil { // Unimplemented options must remain explicit errors.
		return model.BindMount{}, true, err
	}
	bind := model.BindMount{}
	if err := composeBindFields(fields, &bind); err != nil { // The mount must retain literal paths and an actual boolean policy.
		return bind, true, err
	}
	return bind, true, composeBindOptions(fields["bind"])
}

// composeBindFields validates only literal paths and read-only intent without resolving either path locally.
func composeBindFields(fields map[string]*yaml.Node, bind *model.BindMount) error {
	for key, target := range map[string]*string{"source": &bind.Source, "target": &bind.Mount} { // Source and destination have distinct host/container ownership.
		node := fields[key]
		if node == nil || node.Kind != yaml.ScalarNode || node.Tag != "!!str" || node.Value == "" {
			return fmt.Errorf("Compose bind mounts require literal source and target paths")
		}
		*target = node.Value
	}
	if node := fields["read_only"]; node != nil { // Omission preserves Compose's writable default.
		if node.Tag != "!!bool" || node.Decode(&bind.ReadOnly) != nil {
			return fmt.Errorf("Compose bind read_only must be boolean")
		}
	}
	return nil
}

// composeBindOptions supports existing paths and private propagation consistently on Docker and K3s.
func composeBindOptions(node *yaml.Node) error {
	if node == nil { // Default propagation is private and server paths must already exist.
		return nil
	}
	fields, err := composeMapping(node, "bind options", []string{"propagation", "create_host_path"})
	if err != nil { // Driver-specific labeling cannot silently alter host access.
		return err
	}
	if value := fields["propagation"]; value != nil && value.Value != "rprivate" { // Shared propagation is not portable across the existing backends.
		return fmt.Errorf("Compose bind propagation supports rprivate only")
	}
	if value := fields["create_host_path"]; value != nil && (value.Tag != "!!bool" || value.Value != "false") { // Conversion uses existing server paths and never creates arbitrary host directories.
		return fmt.Errorf("Use existing server bind paths with create_host_path: false")
	}
	return nil
}

// composeBindSource maps relative project paths into an explicit server root, without assuming laptop paths exist there.
func composeBindSource(source, root string) (string, error) {
	if strings.ContainsAny(source, "$\x00\\~") { // Neither shell expansion nor Windows path reinterpretation is performed.
		return "", fmt.Errorf("Compose bind sources must be literal Linux server paths")
	}
	if strings.HasPrefix(source, "/") { // Explicit absolute server paths keep their authored identity.
		return source, nil
	}
	if !composeMountTarget(root) { // A relative source cannot silently acquire the developer's local directory as its server root.
		return "", fmt.Errorf("Relative Compose bind mounts require --bind-root /absolute/server/project/path")
	}
	relative := path.Clean(source)
	if relative == ".." || strings.HasPrefix(relative, "../") { // The selected root is an explicit containment boundary.
		return "", fmt.Errorf("Compose bind source escapes --bind-root")
	}
	return path.Join(root, relative), nil
}
