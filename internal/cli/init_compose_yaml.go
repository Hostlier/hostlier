package cli

import (
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// composeYAMLExpansion bounds the expanded graph as well as the original file's size.
type composeYAMLExpansion struct {
	remaining int
	active    map[*yaml.Node]bool
}

// expandComposeYAML resolves aliases and YAML merge keys without reading external resources.
func expandComposeYAML(node *yaml.Node) (*yaml.Node, error) {
	expansion := composeYAMLExpansion{remaining: 10000, active: map[*yaml.Node]bool{}}
	return expansion.expand(node, 0)
}

// expand copies nodes so shared fragments cannot be mutated by another service's overrides.
func (e *composeYAMLExpansion) expand(node *yaml.Node, depth int) (*yaml.Node, error) {
	e.remaining--
	// Cycles, alias bombs and deep trees fail before schema translation or serialization.
	if !e.withinBounds(node, depth) {
		return nil, fmt.Errorf("Compose YAML contains recursive aliases or exceeds expansion limits")
	}
	e.active[node] = true
	defer delete(e.active, node)
	// Each alias is counted again when expanded, bounding repeated large fragments.
	if node.Kind == yaml.AliasNode {
		return e.expand(node.Alias, depth+1)
	}
	// Only Compose's reset and replacement tags may cross into the override merger.
	if !composeYAMLTag(node.Tag) {
		return nil, fmt.Errorf("Unsupported Compose YAML tag")
	}
	copy := *node
	copy.Anchor, copy.Alias, copy.Content = "", nil, nil
	// Expand every subtree before interpreting mappings or their merge operands.
	for _, child := range node.Content {
		expanded, err := e.expand(child, depth+1)
		// Never return a partially expanded tree as a usable Compose file.
		if err != nil {
			return nil, err
		}
		copy.Content = append(copy.Content, expanded)
	}
	// YAML merges apply only to mappings; sequences retain exact item order.
	if copy.Kind == yaml.MappingNode {
		return mergeComposeYAML(&copy)
	}
	return &copy, nil
}

// composeYAMLTag admits ordinary YAML scalars plus the two explicit Compose merge directives.
func composeYAMLTag(tag string) bool {
	return tag == "" || strings.HasPrefix(tag, "!!") || tag == "!reset" || tag == "!override"
}

// withinBounds validates both the active traversal path and cumulative expansion size.
func (e *composeYAMLExpansion) withinBounds(node *yaml.Node, depth int) bool {
	return node != nil && depth <= 32 && e.remaining >= 0 && !e.active[node]
}

// mergeComposeYAML gives explicit keys priority and earlier merge operands priority over later ones.
func mergeComposeYAML(node *yaml.Node) (*yaml.Node, error) {
	content := []*yaml.Node{}
	seen := map[string]bool{}
	var merge *yaml.Node
	// Collect explicit keys first so their position relative to << cannot change precedence.
	for i := 0; i < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		identity := key.Tag + ":" + key.Value
		// Duplicate declarations are invalid even when they would shadow an inherited value.
		if key.Kind != yaml.ScalarNode || seen[identity] {
			return nil, fmt.Errorf("Compose YAML has duplicate or invalid mapping keys")
		}
		seen[identity] = true
		// Quoted '<<' is an ordinary string key, not a merge directive.
		if key.Tag == "!!merge" {
			merge = value
			continue
		}
		content = append(content, key, value)
	}
	node.Content = content
	// Ordinary mappings need no merge processing.
	if merge == nil {
		return node, nil
	}
	sources := []*yaml.Node{merge}
	// YAML's merge sequence is ordered from highest to lowest priority.
	if merge.Kind == yaml.SequenceNode {
		sources = merge.Content
	}
	return appendComposeMerges(node, sources, seen)
}

// appendComposeMerges imports only missing keys from already expanded mapping operands.
func appendComposeMerges(node *yaml.Node, sources []*yaml.Node, seen map[string]bool) (*yaml.Node, error) {
	// An invalid operand cannot be silently skipped while accepting the other fragments.
	for _, source := range sources {
		// YAML does not define sequence or scalar mapping merge operands.
		if source.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("Compose YAML merge requires a mapping or a list of mappings")
		}
		// Source mappings are already expanded and duplicate-checked.
		for i := 0; i < len(source.Content); i += 2 {
			key := source.Content[i]
			identity := key.Tag + ":" + key.Value
			// Explicit destination values and earlier fragments retain precedence.
			if !seen[identity] {
				seen[identity] = true
				node.Content = append(node.Content, key, source.Content[i+1])
			}
		}
	}
	return node, nil
}

// validateComposeProjectName accepts literal Compose project metadata without changing app identities.
func validateComposeProjectName(node *yaml.Node) error {
	// Omitted project names keep their ordinary directory-derived meaning in Compose.
	if node == nil {
		return nil
	}
	// The project name is metadata, but invalid or interpolated values still need explicit resolution.
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" || !regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`).MatchString(node.Value) {
		return fmt.Errorf("Compose name must be a literal lowercase project name")
	}
	return nil
}
