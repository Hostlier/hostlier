package config

import (
	"bytes"
	"math"
	"reflect"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// yamlFieldType resolves the Go field type addressed by one YAML mapping key inside a struct or map.
func yamlFieldType(parent reflect.Type, key string) reflect.Type {
	if parent == nil {
		return nil
	}
	for parent.Kind() == reflect.Pointer {
		parent = parent.Elem()
	}
	switch parent.Kind() {
	case reflect.Map:
		return parent.Elem()
	case reflect.Struct:
		return structYAMLFieldType(parent, key)
	default:
		return nil
	}
}

// yamlElemType resolves the Go element type for a YAML sequence node.
func yamlElemType(parent reflect.Type) reflect.Type {
	if parent == nil {
		return nil
	}
	for parent.Kind() == reflect.Pointer {
		parent = parent.Elem()
	}
	if parent.Kind() == reflect.Slice || parent.Kind() == reflect.Array {
		return parent.Elem()
	}
	return nil
}

// structYAMLFieldType matches yaml.v3 struct tag lookup without mutating or instantiating values.
func structYAMLFieldType(t reflect.Type, key string) reflect.Type {
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if !field.IsExported() {
			continue
		}
		name, inline, skip := yamlTagInfo(field)
		if skip {
			continue
		}
		if inline {
			if matched := yamlFieldType(field.Type, key); matched != nil {
				return matched
			}
			continue
		}
		if name == key {
			return field.Type
		}
	}
	return nil
}

// yamlTagInfo extracts the effective YAML field name following gopkg.in/yaml.v3 conventions.
func yamlTagInfo(field reflect.StructField) (name string, inline, skip bool) {
	tag := field.Tag.Get("yaml")
	if tag == "-" {
		return "", false, true
	}
	if tag == "" {
		return strings.ToLower(field.Name), false, false
	}
	parts := strings.Split(tag, ",")
	name = parts[0]
	for _, option := range parts[1:] {
		if option == "inline" {
			inline = true
		}
	}
	if name == "" && !inline {
		name = strings.ToLower(field.Name)
	}
	return name, inline, false
}

// coerceVarNode converts a resolved variable value into a YAML AST node compatible with its explicit or target type.
func coerceVarNode(val VarValue, declaredType string, target reflect.Type, inSecrets bool, label string) (*yaml.Node, error) {
	// Secret entries always decode from exact string nodes so private bytes are never type-mangled.
	if inSecrets && (target == nil || isStringTarget(target)) {
		text, err := varValueAsString(val, label)
		if err != nil {
			return nil, err
		}
		return stringNode(text), nil
	}
	if declaredType != "" {
		return coerceExplicitType(val, declaredType, target, label)
	}
	return coerceTargetType(val, target, label)
}

// coerceExplicitType validates and converts a value against an explicit vars.<NAME>.type declaration.
func coerceExplicitType(val VarValue, kind string, target reflect.Type, label string) (*yaml.Node, error) {
	switch kind {
	case "string":
		text, err := varValueAsString(val, label)
		if err != nil {
			return nil, err
		}
		return stringNode(text), nil
	case "int":
		return parseIntNode(val, false, label)
	case "float":
		return parseFloatNode(val, label)
	case "bool":
		return parseBoolNode(val, label)
	case "list":
		return parseStructuredNode(val, yaml.SequenceNode, "list", label)
	case "map":
		return parseStructuredNode(val, yaml.MappingNode, "map", label)
	case "any", "yaml":
		node, err := parseAnyNode(val, label)
		if err != nil {
			return nil, err
		}
		// Keep string targets exact even when a variable uses type: any.
		if isStringTarget(target) && node.Kind == yaml.ScalarNode && node.Tag != "!!str" {
			return stringNode(node.Value), nil
		}
		return node, nil
	default:
		return nil, invalid("Unsupported variable type for " + label)
	}
}

// coerceTargetType adapts a resolved value to the Go type of the destination .hostlier field.
func coerceTargetType(val VarValue, target reflect.Type, label string) (*yaml.Node, error) {
	if target == nil {
		return defaultVarNode(val)
	}
	for target.Kind() == reflect.Pointer {
		target = target.Elem()
	}
	switch target.Kind() {
	case reflect.String:
		text, err := varValueAsString(val, label)
		if err != nil {
			return nil, err
		}
		return stringNode(text), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return parseIntNode(val, false, label)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return parseIntNode(val, true, label)
	case reflect.Float32, reflect.Float64:
		return parseFloatNode(val, label)
	case reflect.Bool:
		return parseBoolNode(val, label)
	case reflect.Slice, reflect.Array:
		return parseStructuredNode(val, yaml.SequenceNode, "list", label)
	case reflect.Map, reflect.Struct:
		return parseStructuredNode(val, yaml.MappingNode, "map", label)
	case reflect.Interface:
		return parseAnyNode(val, label)
	default:
		return defaultVarNode(val)
	}
}

// defaultVarNode preserves structured YAML values and treats raw string values as exact strings.
func defaultVarNode(val VarValue) (*yaml.Node, error) {
	if val.Node != nil {
		return cloneYAMLNode(val.Node), nil
	}
	return stringNode(val.String), nil
}

// isStringTarget reports whether the destination Go type is string or *string.
func isStringTarget(target reflect.Type) bool {
	if target == nil {
		return false
	}
	for target.Kind() == reflect.Pointer {
		target = target.Elem()
	}
	return target.Kind() == reflect.String
}

// varValueAsString renders a scalar variable value to string and rejects structured collections.
func varValueAsString(val VarValue, label string) (string, error) {
	if val.Node == nil {
		return val.String, nil
	}
	if val.Node.Kind != yaml.ScalarNode {
		return "", invalid("Variable " + label + " cannot be formatted as a string")
	}
	if val.Node.Tag == "!!null" {
		return "", nil
	}
	return val.Node.Value, nil
}

// parseIntNode converts a scalar value into a canonical !!int YAML node.
func parseIntNode(val VarValue, unsigned bool, label string) (*yaml.Node, error) {
	raw := val.String
	if val.Node != nil {
		if val.Node.Kind != yaml.ScalarNode {
			return nil, invalid("Variable " + label + " must be an integer")
		}
		if val.Node.Tag == "!!int" {
			return cloneYAMLNode(val.Node), nil
		}
		if val.Node.Tag != "!!str" {
			return nil, invalid("Variable " + label + " must be an integer")
		}
		raw = val.Node.Value
	}
	trimmed := strings.TrimSpace(raw)
	if unsigned {
		parsed, err := strconv.ParseUint(trimmed, 0, 64)
		if err != nil {
			return nil, invalid("Variable " + label + " must be a non-negative integer")
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.FormatUint(parsed, 10)}, nil
	}
	parsed, err := strconv.ParseInt(trimmed, 0, 64)
	if err != nil {
		return nil, invalid("Variable " + label + " must be an integer")
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.FormatInt(parsed, 10)}, nil
}

// parseFloatNode converts a scalar value into a canonical finite !!float YAML node.
func parseFloatNode(val VarValue, label string) (*yaml.Node, error) {
	raw := val.String
	if val.Node != nil {
		if val.Node.Kind != yaml.ScalarNode {
			return nil, invalid("Variable " + label + " must be a number")
		}
		if val.Node.Tag == "!!float" || val.Node.Tag == "!!int" {
			return cloneYAMLNode(val.Node), nil
		}
		if val.Node.Tag != "!!str" {
			return nil, invalid("Variable " + label + " must be a number")
		}
		raw = val.Node.Value
	}
	parsed, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		return nil, invalid("Variable " + label + " must be a finite number")
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!float", Value: strconv.FormatFloat(parsed, 'g', -1, 64)}, nil
}

// parseBoolNode converts a scalar value into a canonical !!bool YAML node.
func parseBoolNode(val VarValue, label string) (*yaml.Node, error) {
	raw := val.String
	if val.Node != nil {
		if val.Node.Kind != yaml.ScalarNode {
			return nil, invalid("Variable " + label + " must be a boolean")
		}
		if val.Node.Tag == "!!bool" {
			return cloneYAMLNode(val.Node), nil
		}
		if val.Node.Tag != "!!str" {
			return nil, invalid("Variable " + label + " must be a boolean")
		}
		raw = val.Node.Value
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true":
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"}, nil
	case "false":
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "false"}, nil
	default:
		return nil, invalid("Variable " + label + " must be true or false")
	}
}

// parseStructuredNode decodes a YAML sequence or mapping safely without aliases or unbounded nesting.
func parseStructuredNode(val VarValue, wantKind yaml.Kind, kindName, label string) (*yaml.Node, error) {
	if val.Node != nil {
		if val.Node.Kind == wantKind {
			return cloneYAMLNode(val.Node), nil
		}
		if val.Node.Kind != yaml.ScalarNode || val.Node.Tag != "!!str" {
			return nil, invalid("Variable " + label + " must be a " + kindName)
		}
		node, err := parseBoundedYAMLValue(val.Node.Value, label)
		if err != nil || node.Kind != wantKind {
			return nil, invalid("Variable " + label + " must be a valid YAML " + kindName)
		}
		return node, nil
	}
	node, err := parseBoundedYAMLValue(val.String, label)
	if err != nil || node.Kind != wantKind {
		return nil, invalid("Variable " + label + " must be a valid YAML " + kindName)
	}
	return node, nil
}

// parseAnyNode preserves structured YAML nodes or parses bounded YAML from string inputs.
func parseAnyNode(val VarValue, label string) (*yaml.Node, error) {
	if val.Node != nil {
		return cloneYAMLNode(val.Node), nil
	}
	if val.String == "" {
		return stringNode(""), nil
	}
	return parseBoundedYAMLValue(val.String, label)
}

// parseBoundedYAMLValue parses one alias-free YAML value without echoing caller data in errors.
func parseBoundedYAMLValue(raw, label string) (*yaml.Node, error) {
	if len(raw) > 65536 {
		return nil, invalid("Variable " + label + " exceeds 64 KiB")
	}
	var tree yaml.Node
	if err := yaml.Unmarshal([]byte(raw), &tree); err != nil {
		return nil, invalid("Variable " + label + " contains invalid YAML")
	}
	if err := validateYAMLTree(&tree, 0); err != nil {
		return nil, err
	}
	if len(tree.Content) != 1 {
		return nil, invalid("Variable " + label + " must contain exactly one YAML value")
	}
	// Reject multi-document streams embedded inside a variable value.
	decoder := yaml.NewDecoder(bytes.NewReader([]byte(raw)))
	var first, extra yaml.Node
	if err := decoder.Decode(&first); err != nil {
		return nil, invalid("Variable " + label + " contains invalid YAML")
	}
	if err := decoder.Decode(&extra); err == nil {
		return nil, invalid("Variable " + label + " must contain exactly one YAML value")
	}
	return cloneYAMLNode(tree.Content[0]), nil
}

// stringNode constructs an explicit !!str YAML scalar node without quoting ambiguities.
func stringNode(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
}

// cloneYAMLNode produces a deep copy so reusing one variable value never shares mutable AST nodes.
func cloneYAMLNode(n *yaml.Node) *yaml.Node {
	if n == nil {
		return nil
	}
	copy := *n
	copy.Alias = nil
	if len(n.Content) > 0 {
		copy.Content = make([]*yaml.Node, len(n.Content))
		for i, child := range n.Content {
			copy.Content[i] = cloneYAMLNode(child)
		}
	}
	return &copy
}
