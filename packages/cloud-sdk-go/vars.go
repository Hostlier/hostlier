package cloudsdk

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	sdkproject "hostlier/packages/cloud-sdk-go/internal/project"
)

var sdkVarName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,127}$`)

var sdkIntFields = map[string]bool{
	"version": true, "port": true, "replicas": true, "timeoutSeconds": true, "idleTimeoutSeconds": true,
	"graceSeconds": true, "minReplicas": true, "maxReplicas": true, "targetCPUUtilization": true,
	"targetMemoryUtilization": true, "stabilizationWindowSeconds": true, "scaleDownDelaySeconds": true,
	"maxBodyBytes": true, "maxHeaderBytes": true, "requestTimeoutSeconds": true,
	"responseHeaderTimeoutSeconds": true, "readHeaderTimeoutSeconds": true, "maxConcurrentStreams": true,
	"maxRecvMsgBytes": true, "maxSendMsgBytes": true, "runAsUser": true, "runAsGroup": true,
	"fsGroup": true, "maxAttempts": true, "initialDelaySeconds": true, "periodSeconds": true,
}

var sdkUintFields = map[string]bool{"mode": true}

var sdkBoolFields = map[string]bool{
	"stripPrefix": true, "streaming": true, "websocket": true, "required": true, "readOnly": true,
	"readOnlyRootFilesystem": true, "allowPrivilegeEscalation": true, "runAsNonRoot": true, "privileged": true,
}

var sdkListFields = map[string]bool{
	"command": true, "args": true, "exec": true, "httpVersions": true, "consumers": true,
	"protocols": true, "steps": true, "methods": true, "paths": true,
}

var sdkMapFields = map[string]bool{
	"source": true, "endpoint": true, "endpoints": true, "proxy": true, "health": true,
	"resources": true, "requests": true, "env": true, "secrets": true, "volumes": true,
	"configs": true, "binds": true, "networks": true, "dependencies": true, "bindings": true,
	"sidecars": true, "cron": true, "exports": true, "shutdown": true, "autoscaling": true,
	"security": true, "fused": true, "workflow": true, "http": true, "grpc": true, "headers": true,
}

var sdkStringMapParents = map[string]bool{"env": true, "secrets": true, "bindings": true, "headers": true}
var sdkStringListParents = map[string]bool{"command": true, "args": true, "exec": true, "httpVersions": true, "consumers": true, "protocols": true}
var sdkStringFields = map[string]bool{
	"name": true, "image": true, "route": true, "swarm": true, "kind": true, "schedule": true,
	"timeZone": true, "workload": true, "exposure": true, "protocol": true, "primaryEndpoint": true,
	"sleepAfter": true, "cpu": true, "memory": true, "mount": true, "size": true, "content": true,
	"secret": true, "file": true, "path": true, "method": true, "url": true, "body": true,
	"type": true, "instance": true, "storage": true, "digest": true, "package": true,
	"upstreamServerName": true, "namespaceImage": true, "dockerfile": true, "context": true,
	"archive": true, "architecture": true, "database": true,
}

type sdkVarSpec struct {
	name         string
	description  string
	kind         string
	required     bool
	secret       bool
	hasDefault   bool
	defaultValue any
}

type sdkVarExpandOptions struct {
	vars            map[string]any
	server          string
	host            string
	domain          string
	swarm           string
	architecture    string
	bundleDirectory string
	resolveDomain   func(context.Context) (string, error)
}

type sdkTemplateSegment struct {
	literal   string
	isExpr    bool
	namespace string
	key       string
}

func cloneVarMap(input map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(input))
	for key, val := range input {
		if !sdkVarName.MatchString(key) {
			return nil, fmt.Errorf("invalid variable name %s", key)
		}
		if s, ok := val.(string); ok && len(s) > 65536 {
			return nil, fmt.Errorf("variable %s exceeds 64 KiB", key)
		}
		cloned, err := cloneAnyValue(val)
		if err != nil {
			return nil, fmt.Errorf("variable %s: %w", key, err)
		}
		out[key] = cloned
	}
	return out, nil
}

func cloneAnyValue(val any) (any, error) {
	if val == nil {
		return nil, nil
	}
	switch v := val.(type) {
	case string, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return v, nil
	default:
		data, err := yaml.Marshal(v)
		if err != nil {
			return nil, errors.New("unsupported variable value")
		}
		if len(data) > 65536 {
			return nil, errors.New("variable value exceeds 64 KiB")
		}
		var out any
		if err := yaml.Unmarshal(data, &out); err != nil {
			return nil, errors.New("unsupported variable value")
		}
		return out, nil
	}
}

func sdkEnvVarCandidates(name string) []string {
	exact := "HOSTLIER_VAR_" + name
	normalized := "HOSTLIER_VAR_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
	if normalized == exact {
		return []string{exact}
	}
	return []string{exact, normalized}
}

func parseSDKTemplateExpr(body string) (string, string, error) {
	if body == "" || strings.ContainsAny(body, " \t\r\n") {
		return "", "", errors.New("invalid template expression")
	}
	ns, key, ok := strings.Cut(body, ".")
	if !ok || ns == "" || key == "" {
		return "", "", errors.New("template expressions must use namespace.name")
	}
	switch ns {
	case "var":
		if !sdkVarName.MatchString(key) {
			return "", "", errors.New("invalid variable name in template expression")
		}
	case "env":
		if !envName.MatchString(key) {
			return "", "", errors.New("invalid environment variable name in template expression")
		}
	case "hostlier":
		switch key {
		case "server", "host", "domain", "swarm", "architecture":
		default:
			return "", "", fmt.Errorf("unsupported hostlier magic variable: hostlier.%s", key)
		}
	case "git":
		switch key {
		case "sha", "short_sha", "branch", "tag":
		default:
			return "", "", fmt.Errorf("unsupported git magic variable: git.%s", key)
		}
	case "time":
		switch key {
		case "utc", "date", "unix":
		default:
			return "", "", fmt.Errorf("unsupported time magic variable: time.%s", key)
		}
	default:
		return "", "", fmt.Errorf("unsupported template namespace: %s", ns)
	}
	return ns, key, nil
}

func parseSDKTemplate(raw string) ([]sdkTemplateSegment, bool, bool, error) {
	var segments []sdkTemplateSegment
	var lit strings.Builder
	var hasExpr, hadEscape bool
	flush := func() {
		if lit.Len() > 0 {
			segments = append(segments, sdkTemplateSegment{literal: lit.String()})
			lit.Reset()
		}
	}
	for i := 0; i < len(raw); {
		if strings.HasPrefix(raw[i:], "$${{") {
			lit.WriteString("${{")
			hadEscape = true
			i += 4
			continue
		}
		if strings.HasPrefix(raw[i:], "${{") {
			end := strings.Index(raw[i+3:], "}}")
			if end < 0 {
				return nil, false, false, errors.New("unclosed template expression")
			}
			body := strings.TrimSpace(raw[i+3 : i+3+end])
			ns, key, err := parseSDKTemplateExpr(body)
			if err != nil {
				return nil, false, false, err
			}
			flush()
			segments = append(segments, sdkTemplateSegment{isExpr: true, namespace: ns, key: key})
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

func extractSDKVarSpecs(project map[string]any) (map[string]sdkVarSpec, error) {
	specs := map[string]sdkVarSpec{}
	raw, exists := project["vars"]
	if !exists {
		return specs, nil
	}
	delete(project, "vars")
	if raw == nil {
		return specs, nil
	}
	mapping, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("vars must be a mapping")
	}
	if len(mapping) > 128 {
		return nil, errors.New("too many declared variables")
	}
	for name, def := range mapping {
		if !sdkVarName.MatchString(name) {
			return nil, fmt.Errorf("invalid variable name in vars: %s", name)
		}
		defMap, isMap := def.(map[string]any)
		if !isMap {
			spec := sdkVarSpec{name: name}
			if def != nil {
				spec.hasDefault = true
				spec.defaultValue = def
			}
			specs[name] = spec
			continue
		}
		spec := sdkVarSpec{name: name}
		for field, val := range defMap {
			switch field {
			case "description":
				s, ok := val.(string)
				if !ok || len(s) > 512 {
					return nil, errors.New("variable description must be a string")
				}
				spec.description = s
			case "type":
				s, ok := val.(string)
				if !ok {
					return nil, errors.New("variable type must be a string")
				}
				switch s {
				case "string", "int", "float", "bool", "list", "map", "any", "yaml":
					spec.kind = s
				default:
					return nil, fmt.Errorf("unsupported variable type for %s", name)
				}
			case "required":
				b, ok := val.(bool)
				if !ok {
					return nil, errors.New("variable required must be true or false")
				}
				spec.required = b
			case "secret":
				b, ok := val.(bool)
				if !ok {
					return nil, errors.New("variable secret must be true or false")
				}
				spec.secret = b
			case "default":
				spec.hasDefault = true
				spec.defaultValue = val
			default:
				return nil, fmt.Errorf("unknown field in variable declaration for %s", name)
			}
		}
		if spec.required && spec.hasDefault {
			return nil, fmt.Errorf("variable %s cannot set both required and default", name)
		}
		specs[name] = spec
	}
	return specs, nil
}

func sdkFieldKind(path []string) string {
	if len(path) == 0 {
		return "any"
	}
	last := path[len(path)-1]
	parent := ""
	if len(path) >= 2 {
		parent = path[len(path)-2]
	}
	if last == "[]" {
		if sdkStringListParents[parent] {
			return "string"
		}
		return "any"
	}
	if sdkStringMapParents[parent] {
		return "string"
	}
	if sdkUintFields[last] {
		return "uint"
	}
	if sdkIntFields[last] {
		return "int"
	}
	if sdkBoolFields[last] {
		return "bool"
	}
	if sdkListFields[last] {
		return "list"
	}
	if sdkMapFields[last] {
		return "map"
	}
	if sdkStringFields[last] {
		return "string"
	}
	return "any"
}

func sdkValueAsString(val any, label string) (string, error) {
	if val == nil {
		return "", nil
	}
	switch v := val.(type) {
	case string:
		return v, nil
	case bool:
		return strconv.FormatBool(v), nil
	case int:
		return strconv.Itoa(v), nil
	case int8:
		return strconv.FormatInt(int64(v), 10), nil
	case int16:
		return strconv.FormatInt(int64(v), 10), nil
	case int32:
		return strconv.FormatInt(int64(v), 10), nil
	case int64:
		return strconv.FormatInt(v, 10), nil
	case uint:
		return strconv.FormatUint(uint64(v), 10), nil
	case uint8:
		return strconv.FormatUint(uint64(v), 10), nil
	case uint16:
		return strconv.FormatUint(uint64(v), 10), nil
	case uint32:
		return strconv.FormatUint(uint64(v), 10), nil
	case uint64:
		return strconv.FormatUint(v, 10), nil
	case float32:
		return strconv.FormatFloat(float64(v), 'g', -1, 32), nil
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64), nil
	default:
		return "", fmt.Errorf("variable %s cannot be formatted as a string", label)
	}
}

func sdkParseInt(val any, unsigned bool, label string) (int, error) {
	switch v := val.(type) {
	case int:
		if unsigned && v < 0 {
			return 0, fmt.Errorf("variable %s must be a non-negative integer", label)
		}
		return v, nil
	case int8, int16, int32, int64:
		n := reflect.ValueOf(v).Int()
		if unsigned && n < 0 {
			return 0, fmt.Errorf("variable %s must be a non-negative integer", label)
		}
		return int(n), nil
	case uint, uint8, uint16, uint32, uint64:
		n := reflect.ValueOf(v).Uint()
		if n > math.MaxInt {
			return 0, fmt.Errorf("variable %s must be an integer", label)
		}
		return int(n), nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v {
			return 0, fmt.Errorf("variable %s must be an integer", label)
		}
		n := int(v)
		if unsigned && n < 0 {
			return 0, fmt.Errorf("variable %s must be a non-negative integer", label)
		}
		return n, nil
	case string:
		trimmed := strings.TrimSpace(v)
		if unsigned {
			u, err := strconv.ParseUint(trimmed, 0, 64)
			if err != nil || u > math.MaxInt {
				return 0, fmt.Errorf("variable %s must be a non-negative integer", label)
			}
			return int(u), nil
		}
		n, err := strconv.ParseInt(trimmed, 0, 64)
		if err != nil {
			return 0, fmt.Errorf("variable %s must be an integer", label)
		}
		return int(n), nil
	default:
		return 0, fmt.Errorf("variable %s must be an integer", label)
	}
}

func sdkParseFloat(val any, label string) (float64, error) {
	switch v := val.(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, fmt.Errorf("variable %s must be a finite number", label)
		}
		return v, nil
	case float32:
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, fmt.Errorf("variable %s must be a finite number", label)
		}
		return f, nil
	case int, int8, int16, int32, int64:
		return float64(reflect.ValueOf(v).Int()), nil
	case uint, uint8, uint16, uint32, uint64:
		return float64(reflect.ValueOf(v).Uint()), nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, fmt.Errorf("variable %s must be a finite number", label)
		}
		return f, nil
	default:
		return 0, fmt.Errorf("variable %s must be a finite number", label)
	}
}

func sdkParseBool(val any, label string) (bool, error) {
	switch v := val.(type) {
	case bool:
		return v, nil
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
	}
	return false, fmt.Errorf("variable %s must be true or false", label)
}

func sdkParseBoundedYAML(raw, label string) (any, error) {
	if len(raw) > 65536 {
		return nil, fmt.Errorf("variable %s exceeds 64 KiB", label)
	}
	decoder := yaml.NewDecoder(bytes.NewReader([]byte(raw)))
	var doc yaml.Node
	if err := decoder.Decode(&doc); err != nil {
		return nil, fmt.Errorf("variable %s contains invalid YAML", label)
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("variable %s must contain exactly one YAML value", label)
	}
	if sdkproject.HasAlias(&doc) {
		return nil, errors.New("YAML aliases are not allowed in variable values")
	}
	var out any
	if err := doc.Decode(&out); err != nil {
		return nil, fmt.Errorf("variable %s contains invalid YAML", label)
	}
	return out, nil
}

func sdkParseList(val any, label string) ([]any, error) {
	if list, ok := val.([]any); ok {
		cloned, err := cloneAnyValue(list)
		if err != nil {
			return nil, err
		}
		return cloned.([]any), nil
	}
	if s, ok := val.(string); ok {
		parsed, err := sdkParseBoundedYAML(s, label)
		if err != nil {
			return nil, err
		}
		if list, ok := parsed.([]any); ok {
			return list, nil
		}
	}
	return nil, fmt.Errorf("variable %s must be a list", label)
}

func sdkParseMap(val any, label string) (map[string]any, error) {
	if m, ok := val.(map[string]any); ok {
		cloned, err := cloneAnyValue(m)
		if err != nil {
			return nil, err
		}
		return cloned.(map[string]any), nil
	}
	if s, ok := val.(string); ok {
		parsed, err := sdkParseBoundedYAML(s, label)
		if err != nil {
			return nil, err
		}
		if m, ok := parsed.(map[string]any); ok {
			return m, nil
		}
	}
	return nil, fmt.Errorf("variable %s must be a map", label)
}

func sdkCoerceValue(val any, declaredType, targetKind string, inSecrets bool, label string) (any, error) {
	if inSecrets && targetKind == "string" {
		return sdkValueAsString(val, label)
	}
	kind := declaredType
	if kind == "" {
		kind = targetKind
	}
	var (
		resolved any
		err      error
	)
	switch kind {
	case "string":
		resolved, err = sdkValueAsString(val, label)
	case "int":
		resolved, err = sdkParseInt(val, false, label)
	case "uint":
		resolved, err = sdkParseInt(val, true, label)
	case "float":
		resolved, err = sdkParseFloat(val, label)
	case "bool":
		resolved, err = sdkParseBool(val, label)
	case "list":
		resolved, err = sdkParseList(val, label)
	case "map":
		resolved, err = sdkParseMap(val, label)
	default:
		resolved, err = cloneAnyValue(val)
	}
	if err != nil {
		return nil, err
	}
	// String destinations (such as env.* or route) must receive strings even for typed non-string vars.
	if targetKind == "string" {
		return sdkValueAsString(resolved, label)
	}
	return resolved, nil
}

type sdkVarExpander struct {
	ctx            context.Context
	opts           sdkVarExpandOptions
	specs          map[string]sdkVarSpec
	explicit       map[string]any
	cache          map[string]any
	resolving      map[string]bool
	gitCache       map[string]string
	expandedRoutes map[string]bool
	domain         string
	hasDomain      bool
	now            time.Time
	defaultDepth   int
}

func expandSDKProjectVars(ctx context.Context, project map[string]any, opts sdkVarExpandOptions) (map[string]any, map[string]bool, error) {
	specs, err := extractSDKVarSpecs(project)
	if err != nil {
		return nil, nil, err
	}
	explicit, err := cloneVarMap(opts.vars)
	if err != nil {
		return nil, nil, err
	}
	exp := &sdkVarExpander{
		ctx:            ctx,
		opts:           opts,
		specs:          specs,
		explicit:       explicit,
		cache:          map[string]any{},
		resolving:      map[string]bool{},
		gitCache:       map[string]string{},
		expandedRoutes: map[string]bool{},
		domain:         opts.domain,
		hasDomain:      opts.domain != "",
		now:            time.Now().UTC(),
	}
	expanded, err := exp.expandValue(project, nil, false, false)
	if err != nil {
		return nil, nil, err
	}
	out, ok := expanded.(map[string]any)
	if !ok {
		return nil, nil, errors.New("bundle must contain a project mapping")
	}
	requiredNames := make([]string, 0, len(specs))
	for name, spec := range specs {
		if spec.required {
			requiredNames = append(requiredNames, name)
		}
	}
	sort.Strings(requiredNames)
	for _, name := range requiredNames {
		if _, err := exp.resolveVar(name, specs[name].secret); err != nil {
			return nil, nil, err
		}
	}
	return out, exp.expandedRoutes, nil
}

func (e *sdkVarExpander) resolveGit(key string) (string, error) {
	if cached, ok := e.gitCache[key]; ok {
		return cached, nil
	}
	if e.opts.bundleDirectory == "" {
		return "", fmt.Errorf("magic variable git.%s requires a bundle directory", key)
	}
	var gitArgs []string
	switch key {
	case "sha":
		gitArgs = []string{"rev-parse", "HEAD"}
	case "short_sha":
		gitArgs = []string{"rev-parse", "--short=7", "HEAD"}
	case "branch":
		gitArgs = []string{"rev-parse", "--abbrev-ref", "HEAD"}
	case "tag":
		gitArgs = []string{"describe", "--tags", "--exact-match"}
	default:
		return "", fmt.Errorf("unsupported git magic variable: git.%s", key)
	}
	args := append([]string{"-C", e.opts.bundleDirectory}, gitArgs...)
	out, err := exec.CommandContext(e.ctx, "git", args...).Output()
	if err != nil {
		return "", fmt.Errorf("magic variable git.%s requires a git repository with matching commit metadata", key)
	}
	value := strings.TrimSpace(string(out))
	if value == "" {
		return "", fmt.Errorf("magic variable git.%s is empty", key)
	}
	e.gitCache[key] = value
	return value, nil
}

func (e *sdkVarExpander) resolveBuiltin(namespace, key string) (any, error) {
	switch namespace {
	case "env":
		val, ok := os.LookupEnv(key)
		if !ok {
			return nil, fmt.Errorf("missing environment variable %s", key)
		}
		if len(val) > 65536 {
			return nil, fmt.Errorf("environment variable %s exceeds 64 KiB", key)
		}
		return val, nil
	case "time":
		switch key {
		case "utc":
			return e.now.Format(time.RFC3339), nil
		case "date":
			return e.now.Format("2006-01-02"), nil
		case "unix":
			return int(e.now.Unix()), nil
		}
	case "git":
		return e.resolveGit(key)
	case "hostlier":
		switch key {
		case "server":
			if e.opts.server == "" {
				return nil, errors.New("magic variable hostlier.server requires a configured server profile")
			}
			return e.opts.server, nil
		case "host":
			if e.opts.host != "" {
				return e.opts.host, nil
			}
			return "local", nil
		case "swarm":
			if e.opts.swarm == "" {
				return nil, errors.New("magic variable hostlier.swarm requires a configured swarm")
			}
			return e.opts.swarm, nil
		case "architecture":
			if e.opts.architecture == "" {
				return nil, errors.New("magic variable hostlier.architecture requires a configured architecture")
			}
			return e.opts.architecture, nil
		case "domain":
			if e.hasDomain {
				return e.domain, nil
			}
			if e.opts.resolveDomain != nil {
				domain, err := e.opts.resolveDomain(e.ctx)
				if err != nil {
					return nil, err
				}
				if domain != "" {
					e.domain = domain
					e.hasDomain = true
					return domain, nil
				}
			}
			return nil, errors.New("magic variable hostlier.domain requires Domain option or controller domain discovery")
		}
	}
	return nil, fmt.Errorf("unsupported magic variable: %s.%s", namespace, key)
}

func (e *sdkVarExpander) resolveVar(name string, allowSecret bool) (any, error) {
	if cached, ok := e.cache[name]; ok {
		return cached, nil
	}
	if e.resolving[name] {
		return nil, fmt.Errorf("circular variable reference involving %s", name)
	}
	if val, ok := e.explicit[name]; ok {
		cloned, err := cloneAnyValue(val)
		if err != nil {
			return nil, err
		}
		e.cache[name] = cloned
		return cloned, nil
	}
	for _, candidate := range sdkEnvVarCandidates(name) {
		if val, ok := os.LookupEnv(candidate); ok {
			if len(val) > 65536 {
				return nil, fmt.Errorf("variable %s exceeds 64 KiB", name)
			}
			e.cache[name] = val
			return val, nil
		}
	}
	spec := e.specs[name]
	if spec.hasDefault {
		if e.defaultDepth >= 8 {
			return nil, errors.New("variable default nesting exceeds limit")
		}
		e.resolving[name] = true
		e.defaultDepth++
		cloned, err := cloneAnyValue(spec.defaultValue)
		if err == nil {
			cloned, err = e.expandValue(cloned, nil, false, spec.secret || allowSecret)
		}
		delete(e.resolving, name)
		e.defaultDepth--
		if err != nil {
			return nil, err
		}
		e.cache[name] = cloned
		return cloned, nil
	}
	candidates := sdkEnvVarCandidates(name)
	return nil, fmt.Errorf("missing required variable %s (pass Vars[%q] or set %s)", name, name, candidates[len(candidates)-1])
}

func (e *sdkVarExpander) resolveExpr(namespace, key string, allowSecret bool) (any, sdkVarSpec, error) {
	if namespace == "var" {
		spec := e.specs[key]
		if spec.secret && !allowSecret {
			return nil, spec, fmt.Errorf("secret variable %s can only be referenced in secrets", key)
		}
		val, err := e.resolveVar(key, allowSecret)
		return val, spec, err
	}
	val, err := e.resolveBuiltin(namespace, key)
	return val, sdkVarSpec{}, err
}

func (e *sdkVarExpander) recordRouteExpansion(path []string) {
	if len(path) == 1 && path[0] == "route" {
		e.expandedRoutes["primary"] = true
	}
	if len(path) == 2 && path[0] == "endpoint" && path[1] == "route" {
		e.expandedRoutes["primary"] = true
	}
	if len(path) == 3 && path[0] == "endpoints" && path[2] == "route" {
		e.expandedRoutes["endpoint:"+path[1]] = true
	}
}

func (e *sdkVarExpander) expandString(raw string, path []string, inSecrets, allowSecret bool) (any, error) {
	if !strings.Contains(raw, "${{") {
		return raw, nil
	}
	segments, hasExpr, hadEscape, err := parseSDKTemplate(raw)
	if err != nil {
		return nil, err
	}
	if !hasExpr {
		var out strings.Builder
		for _, seg := range segments {
			out.WriteString(seg.literal)
		}
		return out.String(), nil
	}
	e.recordRouteExpansion(path)
	if len(segments) == 1 && segments[0].isExpr && !hadEscape {
		seg := segments[0]
		val, spec, err := e.resolveExpr(seg.namespace, seg.key, allowSecret)
		if err != nil {
			return nil, err
		}
		return sdkCoerceValue(val, spec.kind, sdkFieldKind(path), inSecrets, seg.namespace+"."+seg.key)
	}
	var out strings.Builder
	for _, seg := range segments {
		if !seg.isExpr {
			out.WriteString(seg.literal)
			continue
		}
		val, spec, err := e.resolveExpr(seg.namespace, seg.key, allowSecret)
		if err != nil {
			return nil, err
		}
		label := seg.namespace + "." + seg.key
		if spec.kind != "" {
			val, err = sdkCoerceValue(val, spec.kind, "any", false, label)
			if err != nil {
				return nil, err
			}
		}
		part, err := sdkValueAsString(val, label)
		if err != nil {
			return nil, err
		}
		out.WriteString(part)
		if out.Len() > 65536 {
			return nil, errors.New("expanded value exceeds 64 KiB")
		}
	}
	return out.String(), nil
}

func (e *sdkVarExpander) expandValue(value any, path []string, inSecrets, allowSecret bool) (any, error) {
	switch v := value.(type) {
	case string:
		return e.expandString(v, path, inSecrets, allowSecret)
	case []any:
		out := make([]any, len(v))
		elemPath := append(append([]string(nil), path...), "[]")
		for i, elem := range v {
			expanded, err := e.expandValue(elem, elemPath, inSecrets, allowSecret)
			if err != nil {
				return nil, err
			}
			out[i] = expanded
		}
		return out, nil
	case map[string]any:
		atProject := len(path) == 0 || (len(path) == 2 && path[0] == "sidecars")
		out := make(map[string]any, len(v))
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, rawKey := range keys {
			key := rawKey
			if strings.Contains(rawKey, "${{") {
				expandedKey, err := e.expandString(rawKey, []string{""}, false, false)
				if err != nil {
					return nil, err
				}
				key, err = sdkValueAsString(expandedKey, rawKey)
				if err != nil {
					return nil, err
				}
			}
			childInSecrets := inSecrets || (atProject && key == "secrets")
			childAllowSecret := allowSecret || childInSecrets
			childPath := append(append([]string(nil), path...), key)
			expandedVal, err := e.expandValue(v[rawKey], childPath, childInSecrets, childAllowSecret)
			if err != nil {
				return nil, err
			}
			out[key] = expandedVal
		}
		return out, nil
	default:
		return value, nil
	}
}
