package config

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"hostlier/internal/model"
)

var (
	varNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,127}$`)
	// projectReflectType anchors schema-aware type coercion to model.Project.
	projectReflectType = reflect.TypeOf(model.Project{})
)

// VarValue carries a resolved deploy-time value from string input or structured YAML.
type VarValue struct {
	String    string
	Node      *yaml.Node
	Sensitive bool
}

// VarSpec describes an optional declaration in the top-level vars block of .hostlier.
type VarSpec struct {
	Name        string
	Description string
	Type        string
	Required    bool
	Secret      bool
	HasDefault  bool
	Default     *yaml.Node
}

// VariableOptions supplies deploy-time variable values, interactive prompts, and built-in magic variables.
type VariableOptions struct {
	LookupVar     func(name string, spec VarSpec) (VarValue, bool, error)
	PromptVar     func(name string, spec VarSpec, sensitive bool) (VarValue, bool, error)
	LookupBuiltin func(namespace, key string) (VarValue, error)
}

// ParseVarAssignment parses one CLI --var KEY=VALUE argument.
func ParseVarAssignment(raw string) (string, string, error) {
	key, value, ok := strings.Cut(raw, "=")
	if !ok || !varNameRE.MatchString(key) {
		return "", "", model.Err("ARGUMENTS", "--var must use KEY=VALUE with a valid variable name")
	}
	if len(value) > 65536 {
		return "", "", invalid("Variable " + key + " exceeds 64 KiB")
	}
	return key, value, nil
}

// EnvVarCandidates returns exact and uppercased HOSTLIER_VAR_* lookup names for a variable.
func EnvVarCandidates(name string) []string {
	exact := "HOSTLIER_VAR_" + name
	normalized := "HOSTLIER_VAR_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
	if normalized == exact {
		return []string{exact}
	}
	return []string{exact, normalized}
}

// ParseVarFile reads one bounded YAML mapping or .env variable file without evaluating templates.
func ParseVarFile(path string) (map[string]VarValue, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 1024*1024+1))
	if err != nil {
		return nil, err
	}
	if len(data) > 1024*1024 {
		return nil, invalid("Variable file exceeds 1 MiB")
	}
	if isDotEnvPath(path) {
		return parseDotEnvVars(data)
	}
	return parseYAMLVarFile(data)
}

// isDotEnvPath detects .env and .env.* filenames explicitly.
func isDotEnvPath(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	return base == ".env" || strings.HasPrefix(base, ".env.") || strings.HasSuffix(base, ".env")
}

// parseYAMLVarFile decodes a single alias-free YAML mapping of deploy-time variables.
func parseYAMLVarFile(data []byte) (map[string]VarValue, error) {
	var tree yaml.Node
	if err := DecodeYAML(data, &tree); err != nil {
		return nil, err
	}
	if len(tree.Content) == 0 {
		return map[string]VarValue{}, nil
	}
	root := tree.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, invalid("Variable file must be a YAML mapping")
	}
	if len(root.Content)/2 > 256 {
		return nil, invalid("Variable file exceeds 256 entries")
	}
	values := make(map[string]VarValue, len(root.Content)/2)
	for i := 0; i+1 < len(root.Content); i += 2 {
		keyNode, valNode := root.Content[i], root.Content[i+1]
		if keyNode.Kind != yaml.ScalarNode || keyNode.Tag != "!!str" || !varNameRE.MatchString(keyNode.Value) {
			return nil, invalid("Invalid variable name in variable file")
		}
		if _, dup := values[keyNode.Value]; dup {
			return nil, invalid("Duplicate variable in variable file: " + keyNode.Value)
		}
		values[keyNode.Value] = VarValue{Node: cloneYAMLNode(valNode)}
	}
	return values, nil
}

// parseDotEnvVars parses KEY=VALUE lines with optional quotes and export prefixes.
func parseDotEnvVars(data []byte) (map[string]VarValue, error) {
	values := map[string]VarValue{}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 4096), 128*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		}
		key, raw, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || !varNameRE.MatchString(key) {
			return nil, invalid("Invalid variable entry in .env variable file")
		}
		val, err := parseDotEnvValue(strings.TrimSpace(raw))
		if err != nil {
			return nil, err
		}
		if len(val) > 65536 {
			return nil, invalid("Variable " + key + " exceeds 64 KiB")
		}
		values[key] = VarValue{String: val}
		if len(values) > 256 {
			return nil, invalid("Variable file exceeds 256 entries")
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, invalid("Cannot read variable file")
	}
	return values, nil
}

// parseDotEnvValue unquotes single- or double-quoted .env values while keeping raw values literal.
func parseDotEnvValue(raw string) (string, error) {
	if len(raw) == 0 {
		return "", nil
	}
	if raw[0] == '\'' {
		if len(raw) < 2 || raw[len(raw)-1] != '\'' {
			return "", invalid("Unclosed single-quoted value in .env variable file")
		}
		return raw[1 : len(raw)-1], nil
	}
	if raw[0] == '"' {
		if len(raw) < 2 || raw[len(raw)-1] != '"' {
			return "", invalid("Unclosed double-quoted value in .env variable file")
		}
		return unescapeDotEnvDoubleQuoted(raw[1 : len(raw)-1]), nil
	}
	return raw, nil
}

// unescapeDotEnvDoubleQuoted handles common escapes in double-quoted .env values.
func unescapeDotEnvDoubleQuoted(raw string) string {
	var out strings.Builder
	out.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+1 < len(raw) {
			i++
			switch raw[i] {
			case 'n':
				out.WriteByte('\n')
			case 'r':
				out.WriteByte('\r')
			case 't':
				out.WriteByte('\t')
			case '"', '\\', '$':
				out.WriteByte(raw[i])
			default:
				out.WriteByte('\\')
				out.WriteByte(raw[i])
			}
			continue
		}
		out.WriteByte(raw[i])
	}
	return out.String()
}

// HasProjectPackages reports whether a .hostlier file declares top-level package or packages without expanding variables.
func HasProjectPackages(path string) (bool, error) {
	var tree yaml.Node
	if err := readYAML(path, &tree); err != nil {
		return false, err
	}
	if len(tree.Content) != 1 || tree.Content[0].Kind != yaml.MappingNode {
		return false, nil
	}
	root := tree.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		key := root.Content[i].Value
		if key == "package" || key == "packages" {
			return true, nil
		}
	}
	return false, nil
}

// ReadProjectTarget reads top-level literal name and on fields from a project manifest without expanding variables.
func ReadProjectTarget(path string) (name, on string, err error) {
	var tree yaml.Node
	if err := readYAML(path, &tree); err != nil {
		return "", "", err
	}
	if len(tree.Content) != 1 || tree.Content[0].Kind != yaml.MappingNode {
		return "", "", nil
	}
	root := tree.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		key := root.Content[i].Value
		val := root.Content[i+1]
		if val.Kind != yaml.ScalarNode || val.Tag != "!!str" {
			continue
		}
		// Skip template expressions here so normal variable expansion resolves them later.
		if strings.Contains(val.Value, "${{") {
			continue
		}
		switch key {
		case "name":
			name = strings.TrimSpace(val.Value)
		case "on":
			on = strings.TrimSpace(val.Value)
		}
	}
	return name, on, nil
}

// templateSegment is either literal text or one parsed ${{ namespace.key }} expression.
type templateSegment struct {
	literal   string
	isExpr    bool
	namespace string
	key       string
}

// parseTemplate splits a string containing ${{ ... }} expressions and $${{ escapes.
func parseTemplate(raw string) (segments []templateSegment, hasExpr bool, hadEscape bool, err error) {
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			segments = append(segments, templateSegment{literal: lit.String()})
			lit.Reset()
		}
	}
	for i := 0; i < len(raw); {
		// Double-dollar before {{ escapes a literal ${{ without evaluating it.
		if strings.HasPrefix(raw[i:], "$${{") {
			lit.WriteString("${{")
			hadEscape = true
			i += 4
			continue
		}
		if strings.HasPrefix(raw[i:], "${{") {
			end := strings.Index(raw[i+3:], "}}")
			if end < 0 {
				return nil, false, false, invalid("Unclosed template expression")
			}
			body := strings.TrimSpace(raw[i+3 : i+3+end])
			ns, key, parseErr := parseTemplateExpr(body)
			if parseErr != nil {
				return nil, false, false, parseErr
			}
			flush()
			segments = append(segments, templateSegment{isExpr: true, namespace: ns, key: key})
			hasExpr = true
			i += 3 + end + 2
			continue
		}
		lit.WriteByte(raw[i])
		i++
	}
	flush()
	return segments, hasExpr, hadEscape, nil
}

// parseTemplateExpr validates one ${{ namespace.key }} reference without arbitrary evaluation.
func parseTemplateExpr(body string) (string, string, error) {
	if body == "" || strings.ContainsAny(body, " \t\r\n") {
		return "", "", invalid("Invalid template expression")
	}
	ns, key, ok := strings.Cut(body, ".")
	if !ok || ns == "" || key == "" {
		return "", "", invalid("Template expressions must use namespace.name")
	}
	switch ns {
	case "var":
		if !varNameRE.MatchString(key) {
			return "", "", invalid("Invalid variable name in template expression")
		}
	case "env":
		if !envRE.MatchString(key) {
			return "", "", invalid("Invalid environment variable name in template expression")
		}
	case "hostlier":
		switch key {
		case "server", "host", "domain", "swarm", "architecture":
		default:
			return "", "", invalid("Unsupported hostlier magic variable: hostlier." + key)
		}
	case "git":
		switch key {
		case "sha", "short_sha", "branch", "tag":
		default:
			return "", "", invalid("Unsupported git magic variable: git." + key)
		}
	case "time":
		switch key {
		case "utc", "date", "unix":
		default:
			return "", "", invalid("Unsupported time magic variable: time." + key)
		}
	default:
		return "", "", invalid("Unsupported template namespace: " + ns)
	}
	return ns, key, nil
}

// varExpander resolves optional vars declarations and expands ${{ ... }} templates across a project YAML tree.
type varExpander struct {
	specs          map[string]VarSpec
	opts           VariableOptions
	cache          map[string]VarValue
	resolving      map[string]bool
	usedOutsideSec map[string]bool
	usedInSec      map[string]bool
	defaultDepth   int
}

// expandProjectTemplate strips top-level vars declarations and expands all template expressions in place.
func expandProjectTemplate(root *yaml.Node, opts VariableOptions) error {
	if root == nil || root.Kind != yaml.MappingNode {
		return nil
	}
	specs, err := extractProjectVars(root)
	if err != nil {
		return err
	}
	exp := &varExpander{
		specs:          specs,
		opts:           opts,
		cache:          map[string]VarValue{},
		resolving:      map[string]bool{},
		usedOutsideSec: map[string]bool{},
		usedInSec:      map[string]bool{},
	}
	// Pre-scan var usages so ad-hoc vars used exclusively in secrets prompt with hidden input.
	if err := exp.scanUsages(root, projectReflectType, false); err != nil {
		return err
	}
	if err := exp.expandNode(root, projectReflectType, false, false); err != nil {
		return err
	}
	// Ensure explicitly required variables are satisfied even if not referenced in a scalar.
	names := make([]string, 0, len(specs))
	for name, spec := range specs {
		if spec.Required {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		spec := specs[name]
		if _, err := exp.resolveVar(name, spec.Secret); err != nil {
			return err
		}
	}
	return nil
}

// extractProjectVars parses and removes the local top-level vars block before strict model decoding.
func extractProjectVars(root *yaml.Node) (map[string]VarSpec, error) {
	specs := map[string]VarSpec{}
	if root.Kind != yaml.MappingNode {
		return specs, nil
	}
	kept := make([]*yaml.Node, 0, len(root.Content))
	var varsNode *yaml.Node
	for i := 0; i+1 < len(root.Content); i += 2 {
		keyNode, valNode := root.Content[i], root.Content[i+1]
		if keyNode.Kind == yaml.ScalarNode && keyNode.Value == "vars" {
			if varsNode != nil {
				return nil, invalid("Duplicate vars block")
			}
			varsNode = valNode
			continue
		}
		kept = append(kept, keyNode, valNode)
	}
	if varsNode == nil {
		return specs, nil
	}
	root.Content = kept
	if varsNode.Kind == yaml.ScalarNode && varsNode.Tag == "!!null" {
		return specs, nil
	}
	if varsNode.Kind != yaml.MappingNode {
		return nil, invalid("vars must be a mapping")
	}
	if len(varsNode.Content)/2 > 128 {
		return nil, invalid("Too many declared variables")
	}
	for i := 0; i+1 < len(varsNode.Content); i += 2 {
		nameNode, defNode := varsNode.Content[i], varsNode.Content[i+1]
		if nameNode.Kind != yaml.ScalarNode || nameNode.Tag != "!!str" || !varNameRE.MatchString(nameNode.Value) {
			return nil, invalid("Invalid variable name in vars")
		}
		if _, dup := specs[nameNode.Value]; dup {
			return nil, invalid("Duplicate variable declaration: " + nameNode.Value)
		}
		spec, err := decodeVarSpec(nameNode.Value, defNode)
		if err != nil {
			return nil, err
		}
		specs[nameNode.Value] = spec
	}
	return specs, nil
}

// decodeVarSpec parses one vars.<NAME> definition mapping or shorthand default value.
func decodeVarSpec(name string, node *yaml.Node) (VarSpec, error) {
	spec := VarSpec{Name: name}
	// Non-mapping entries act as a shorthand default value (e.g. TAG: latest or PORT: 8080).
	if node.Kind != yaml.MappingNode {
		if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
			return spec, nil
		}
		spec.HasDefault = true
		spec.Default = cloneYAMLNode(node)
		return spec, nil
	}
	seen := map[string]bool{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		keyNode, valNode := node.Content[i], node.Content[i+1]
		if keyNode.Kind != yaml.ScalarNode || keyNode.Tag != "!!str" {
			return spec, invalid("Invalid variable declaration for " + name)
		}
		key := keyNode.Value
		if seen[key] {
			return spec, invalid("Duplicate field in variable declaration for " + name)
		}
		seen[key] = true
		switch key {
		case "description":
			if valNode.Kind != yaml.ScalarNode || valNode.Tag != "!!str" || len(valNode.Value) > 512 {
				return spec, invalid("Variable description must be a string")
			}
			spec.Description = valNode.Value
		case "type":
			if valNode.Kind != yaml.ScalarNode || valNode.Tag != "!!str" {
				return spec, invalid("Variable type must be a string")
			}
			switch valNode.Value {
			case "string", "int", "float", "bool", "list", "map", "any", "yaml":
				spec.Type = valNode.Value
			default:
				return spec, invalid("Unsupported variable type for " + name)
			}
		case "required":
			if valNode.Kind != yaml.ScalarNode || valNode.Tag != "!!bool" {
				return spec, invalid("Variable required must be true or false")
			}
			spec.Required = valNode.Value == "true"
		case "secret":
			if valNode.Kind != yaml.ScalarNode || valNode.Tag != "!!bool" {
				return spec, invalid("Variable secret must be true or false")
			}
			spec.Secret = valNode.Value == "true"
		case "default":
			spec.HasDefault = true
			spec.Default = cloneYAMLNode(valNode)
		default:
			return spec, invalid("Unknown field in variable declaration for " + name)
		}
	}
	if spec.Required && spec.HasDefault {
		return spec, invalid("Variable " + name + " cannot set both required and default")
	}
	return spec, nil
}

// scanUsages records where each var.<NAME> is referenced so secret-only vars prompt hidden.
func (e *varExpander) scanUsages(n *yaml.Node, target reflect.Type, inSecrets bool) error {
	switch n.Kind {
	case yaml.MappingNode:
		isProject := isProjectType(target)
		for i := 0; i+1 < len(n.Content); i += 2 {
			keyNode, valNode := n.Content[i], n.Content[i+1]
			if err := e.scanScalar(keyNode, false); err != nil {
				return err
			}
			childInSecrets := inSecrets || (isProject && keyNode.Value == "secrets")
			childType := yamlFieldType(target, keyNode.Value)
			if err := e.scanUsages(valNode, childType, childInSecrets); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		elemType := yamlElemType(target)
		for _, child := range n.Content {
			if err := e.scanUsages(child, elemType, inSecrets); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
		return e.scanScalar(n, inSecrets)
	}
	return nil
}

// scanScalar inspects one string scalar for ${{ var.* }} references.
func (e *varExpander) scanScalar(n *yaml.Node, inSecrets bool) error {
	if n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		return nil
	}
	if !strings.Contains(n.Value, "${{") {
		return nil
	}
	segments, _, _, err := parseTemplate(n.Value)
	if err != nil {
		return err
	}
	for _, seg := range segments {
		if seg.isExpr && seg.namespace == "var" {
			if inSecrets {
				e.usedInSec[seg.key] = true
			} else {
				e.usedOutsideSec[seg.key] = true
			}
		}
	}
	return nil
}

// expandNode recursively expands template expressions in keys, sequences, and scalars.
func (e *varExpander) expandNode(n *yaml.Node, target reflect.Type, inSecrets, allowSecret bool) error {
	switch n.Kind {
	case yaml.MappingNode:
		isProject := isProjectType(target)
		for i := 0; i+1 < len(n.Content); i += 2 {
			keyNode, valNode := n.Content[i], n.Content[i+1]
			if err := e.expandScalar(keyNode, reflect.TypeOf(""), false, false); err != nil {
				return err
			}
			childInSecrets := inSecrets || (isProject && keyNode.Value == "secrets")
			childAllowSecret := allowSecret || childInSecrets
			childType := yamlFieldType(target, keyNode.Value)
			if err := e.expandNode(valNode, childType, childInSecrets, childAllowSecret); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		elemType := yamlElemType(target)
		for _, child := range n.Content {
			if err := e.expandNode(child, elemType, inSecrets, allowSecret); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
		return e.expandScalar(n, target, inSecrets, allowSecret)
	}
	return nil
}

// expandScalar expands one string scalar as either a whole-node typed value or an interpolated string.
func (e *varExpander) expandScalar(n *yaml.Node, target reflect.Type, inSecrets, allowSecret bool) error {
	if n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		return nil
	}
	if !strings.Contains(n.Value, "${{") {
		return nil
	}
	segments, hasExpr, hadEscape, err := parseTemplate(n.Value)
	if err != nil {
		return err
	}
	if !hasExpr {
		// Escaped $${{ produces literal ${{ without invoking any resolvers.
		var lit strings.Builder
		for _, seg := range segments {
			lit.WriteString(seg.literal)
		}
		text := lit.String()
		if inSecrets && strings.HasPrefix(text, "$") {
			text = "$" + text
		}
		*n = *stringNode(text)
		return nil
	}
	// Whole-node single expression preserves non-string types (ints, bools, floats, lists, maps).
	if len(segments) == 1 && segments[0].isExpr && !hadEscape {
		seg := segments[0]
		val, spec, err := e.resolveExpr(seg.namespace, seg.key, allowSecret)
		if err != nil {
			return err
		}
		label := seg.namespace + "." + seg.key
		node, err := coerceVarNode(val, spec.Type, target, inSecrets, label)
		if err != nil {
			return err
		}
		if inSecrets {
			escapeSecretNode(node)
		}
		*n = *node
		return nil
	}
	// Embedded or multi-part expressions always produce a single string scalar.
	var out strings.Builder
	for _, seg := range segments {
		if !seg.isExpr {
			out.WriteString(seg.literal)
			continue
		}
		val, spec, err := e.resolveExpr(seg.namespace, seg.key, allowSecret)
		if err != nil {
			return err
		}
		label := seg.namespace + "." + seg.key
		// Validate explicit var types even when interpolated into a string (e.g. port in a URL).
		if spec.Type != "" {
			coerced, err := coerceExplicitType(val, spec.Type, nil, label)
			if err != nil {
				return err
			}
			val = VarValue{Node: coerced, Sensitive: val.Sensitive}
		}
		part, err := varValueAsString(val, label)
		if err != nil {
			return err
		}
		out.WriteString(part)
		if out.Len() > 65536 {
			return invalid("Expanded value exceeds 64 KiB")
		}
	}
	rendered := out.String()
	// Prevent an expanded expression at position 0 inside secrets from being misread as $ENV_VAR.
	if inSecrets && segments[0].isExpr && strings.HasPrefix(rendered, "$") {
		rendered = "$" + rendered
	}
	*n = *stringNode(rendered)
	return nil
}

// resolveExpr resolves either a deploy-time var or a built-in magic variable and enforces secret placement.
func (e *varExpander) resolveExpr(namespace, key string, allowSecret bool) (VarValue, VarSpec, error) {
	if namespace == "var" {
		spec := e.specs[key]
		if spec.Secret && !allowSecret {
			return VarValue{}, spec, invalid("Secret variable " + key + " can only be referenced in secrets")
		}
		val, err := e.resolveVar(key, allowSecret)
		return val, spec, err
	}
	if e.opts.LookupBuiltin == nil {
		return VarValue{}, VarSpec{}, model.Err("VAR_UNAVAILABLE", "Magic variable "+namespace+"."+key+" is unavailable in this context")
	}
	val, err := e.opts.LookupBuiltin(namespace, key)
	return val, VarSpec{}, err
}

// resolveVar applies deploy-time precedence: explicit input -> default -> interactive prompt -> error.
func (e *varExpander) resolveVar(name string, allowSecret bool) (VarValue, error) {
	if cached, ok := e.cache[name]; ok {
		return cached, nil
	}
	if e.resolving[name] {
		return VarValue{}, invalid("Circular variable reference involving " + name)
	}
	spec := e.specs[name]
	sensitive := spec.Secret || (allowSecret && !e.usedOutsideSec[name])

	if e.opts.LookupVar != nil {
		val, ok, err := e.opts.LookupVar(name, spec)
		if err != nil {
			return VarValue{}, err
		}
		if ok {
			val.Sensitive = val.Sensitive || sensitive
			e.cache[name] = val
			return val, nil
		}
	}
	if spec.HasDefault {
		e.resolving[name] = true
		e.defaultDepth++
		if e.defaultDepth > 8 {
			delete(e.resolving, name)
			e.defaultDepth--
			return VarValue{}, invalid("Variable default nesting exceeds limit")
		}
		defNode := cloneYAMLNode(spec.Default)
		// Defaults expand without secret-dollar escaping so the destination secrets leaf escapes once.
		err := e.expandNode(defNode, nil, false, spec.Secret || allowSecret)
		delete(e.resolving, name)
		e.defaultDepth--
		if err != nil {
			return VarValue{}, err
		}
		val := VarValue{Node: defNode, Sensitive: sensitive}
		e.cache[name] = val
		return val, nil
	}
	if e.opts.PromptVar != nil {
		val, ok, err := e.opts.PromptVar(name, spec, sensitive)
		if err != nil {
			return VarValue{}, err
		}
		if ok {
			val.Sensitive = val.Sensitive || sensitive
			e.cache[name] = val
			return val, nil
		}
	}
	candidates := EnvVarCandidates(name)
	envHint := candidates[len(candidates)-1]
	return VarValue{}, model.Err("VAR_REQUIRED", "Missing required variable "+name+" (pass --var "+name+"=VALUE, --var-file FILE, or set "+envHint+")")
}

// escapeSecretNode ensures expanded secret values are strings and leading dollars are literal.
func escapeSecretNode(n *yaml.Node) {
	if n == nil {
		return
	}
	if n.Kind == yaml.ScalarNode {
		n.Tag = "!!str"
		if strings.HasPrefix(n.Value, "$") {
			n.Value = "$" + n.Value
		}
		return
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			val := n.Content[i+1]
			if val.Kind == yaml.ScalarNode {
				val.Tag = "!!str"
				if strings.HasPrefix(val.Value, "$") {
					val.Value = "$" + val.Value
				}
			}
		}
	}
}

// isProjectType checks whether a reflected type is model.Project or *model.Project.
func isProjectType(t reflect.Type) bool {
	if t == nil {
		return false
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t == projectReflectType
}
