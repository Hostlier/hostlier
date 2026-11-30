package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"hostlier/internal/config"
	"hostlier/internal/model"
)

// projectVarState caches deploy-time inputs, prompted values, and magic variables for one CLI invocation.
type projectVarState struct {
	loaded   bool
	explicit map[string]config.VarValue
	prompted map[string]config.VarValue
	git      map[string]string
	domain   string
	hasDom   bool
	now      time.Time
}

// supportsProjectVarFlags reports whether the normalized command reads a .hostlier project file.
func supportsProjectVarFlags(parsed arguments) bool {
	if len(parsed.args) == 0 {
		return false
	}
	switch parsed.args[0] {
	case "validate", "plan", "deploy", "update":
		return true
	case "sidecar":
		return len(parsed.args) >= 2 && parsed.args[1] == "attach"
	default:
		return false
	}
}

// validateVarFlags restricts --var and --var-file to project-reading commands.
func validateVarFlags(parsed arguments) error {
	if parsed.flags["help"] != "" {
		return nil
	}
	_, hasVar := parsed.flags["var"]
	_, hasFile := parsed.flags["var-file"]
	if (hasVar || hasFile) && !supportsProjectVarFlags(parsed) {
		return model.Err("ARGUMENTS", "--var and --var-file are supported by validate, plan, deploy, update, and sidecar attach")
	}
	return nil
}

// readProjectSources expands deploy-time and magic variables before lowering secrets and decoding .hostlier.
func (s *session) readProjectSources(namespace string) (config.ProjectInput, error) {
	if err := s.ensureExplicitVars(); err != nil {
		return config.ProjectInput{}, err
	}
	return config.ReadProjectSourcesWithVars(s.projectPath(), namespace, s.variableOptions())
}

// varState initializes per-invocation variable caches lazily.
func (s *session) varState() *projectVarState {
	if s.vars == nil {
		s.vars = &projectVarState{
			explicit: map[string]config.VarValue{},
			prompted: map[string]config.VarValue{},
			git:      map[string]string{},
		}
	}
	return s.vars
}

// repeatedFlagValues returns ordered multi-value flag entries with fallback to the single-value map.
func (s *session) repeatedFlagValues(key string) []string {
	if values := s.parsed.repeated[key]; len(values) > 0 {
		return values
	}
	if value := s.flags[key]; value != "" {
		return []string{value}
	}
	return nil
}

// ensureExplicitVars loads --var-file inputs and --var overrides once per invocation.
func (s *session) ensureExplicitVars() error {
	state := s.varState()
	if state.loaded {
		return nil
	}
	// Load --var-file files in invocation order so later files override earlier ones.
	for _, rawPath := range s.repeatedFlagValues("var-file") {
		path := rawPath
		if !filepath.IsAbs(path) {
			path = filepath.Join(s.cwd, path)
		}
		values, err := config.ParseVarFile(path)
		if err != nil {
			return err
		}
		for key, val := range values {
			state.explicit[key] = val
		}
	}
	// Apply --var KEY=VALUE flags in order so explicit flags always override --var-file.
	for _, raw := range s.repeatedFlagValues("var") {
		key, val, err := config.ParseVarAssignment(raw)
		if err != nil {
			return err
		}
		state.explicit[key] = config.VarValue{String: val}
	}
	state.loaded = true
	return nil
}

// variableOptions binds CLI flags, var-files, environment fallbacks, prompts, and built-in magic vars.
func (s *session) variableOptions() config.VariableOptions {
	return config.VariableOptions{
		LookupVar:     s.lookupDeployVar,
		PromptVar:     s.promptDeployVar,
		LookupBuiltin: s.lookupMagicVar,
	}
}

// lookupDeployVar resolves explicit deploy-time inputs in order: --var > --var-file > HOSTLIER_VAR_*.
func (s *session) lookupDeployVar(name string, _ config.VarSpec) (config.VarValue, bool, error) {
	state := s.varState()
	if val, ok := state.explicit[name]; ok {
		return val, true, nil
	}
	if val, ok := state.prompted[name]; ok {
		return val, true, nil
	}
	for _, envKey := range config.EnvVarCandidates(name) {
		if val, ok := s.lookupEnv(envKey); ok {
			if len(val) > 65536 {
				return config.VarValue{}, false, model.Err("INVALID_CONFIG", "Variable "+name+" exceeds 64 KiB")
			}
			return config.VarValue{String: val}, true, nil
		}
	}
	return config.VarValue{}, false, nil
}

// promptDeployVar asks an interactive terminal for a missing variable once per invocation.
func (s *session) promptDeployVar(name string, spec config.VarSpec, sensitive bool) (config.VarValue, bool, error) {
	if !s.interactive {
		return config.VarValue{}, false, nil
	}
	state := s.varState()
	if val, ok := state.prompted[name]; ok {
		return val, true, nil
	}
	question := "Enter value for " + name
	if spec.Description != "" {
		question += " (" + spec.Description + ")"
	}
	question += ": "
	answer, err := s.ask(question, sensitive)
	if err != nil {
		return config.VarValue{}, false, err
	}
	if len(answer) > 65536 {
		return config.VarValue{}, false, model.Err("INVALID_CONFIG", "Variable "+name+" exceeds 64 KiB")
	}
	val := config.VarValue{String: answer, Sensitive: sensitive}
	state.prompted[name] = val
	return val, true, nil
}

// lookupEnv reads from injected test environments when present, otherwise the local process environment.
func (s *session) lookupEnv(name string) (string, bool) {
	if s.options.Environment != nil {
		val, ok := s.options.Environment[name]
		return val, ok
	}
	return os.LookupEnv(name)
}

// lookupMagicVar resolves built-in env.*, time.*, git.*, and hostlier.* magic variables lazily.
func (s *session) lookupMagicVar(namespace, key string) (config.VarValue, error) {
	switch namespace {
	case "env":
		val, ok := s.lookupEnv(key)
		if !ok {
			return config.VarValue{}, model.Err("VAR_REQUIRED", "Missing environment variable "+key)
		}
		if len(val) > 65536 {
			return config.VarValue{}, model.Err("INVALID_CONFIG", "Environment variable "+key+" exceeds 64 KiB")
		}
		return config.VarValue{String: val}, nil
	case "time":
		return s.lookupTimeMagicVar(key)
	case "git":
		return s.lookupGitMagicVar(key)
	case "hostlier":
		return s.lookupHostlierMagicVar(key)
	default:
		return config.VarValue{}, model.Err("INVALID_CONFIG", "Unsupported template namespace: "+namespace)
	}
}

// lookupTimeMagicVar captures one invocation timestamp so repeated references stay consistent.
func (s *session) lookupTimeMagicVar(key string) (config.VarValue, error) {
	state := s.varState()
	if state.now.IsZero() {
		if s.options.Now != nil {
			state.now = s.options.Now().UTC()
		} else {
			state.now = time.Now().UTC()
		}
	}
	switch key {
	case "utc":
		return config.VarValue{String: state.now.Format(time.RFC3339)}, nil
	case "date":
		return config.VarValue{String: state.now.Format("2006-01-02")}, nil
	case "unix":
		return config.VarValue{
			Node: &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.FormatInt(state.now.Unix(), 10)},
		}, nil
	default:
		return config.VarValue{}, model.Err("INVALID_CONFIG", "Unsupported time magic variable: time."+key)
	}
}

// lookupGitMagicVar reads local git repository metadata relative to the selected .hostlier file.
func (s *session) lookupGitMagicVar(key string) (config.VarValue, error) {
	state := s.varState()
	if cached, ok := state.git[key]; ok {
		return config.VarValue{String: cached}, nil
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
		return config.VarValue{}, model.Err("INVALID_CONFIG", "Unsupported git magic variable: git."+key)
	}
	dir := filepath.Dir(s.projectPath())
	args := append([]string{"-C", dir}, gitArgs...)
	out, err := exec.CommandContext(s.ctx, "git", args...).Output()
	if err != nil {
		return config.VarValue{}, model.Err("VAR_UNAVAILABLE", "Magic variable git."+key+" requires a git repository with matching commit metadata")
	}
	value := strings.TrimSpace(string(out))
	if value == "" {
		return config.VarValue{}, model.Err("VAR_UNAVAILABLE", "Magic variable git."+key+" is empty")
	}
	state.git[key] = value
	return config.VarValue{String: value}, nil
}

// lookupHostlierMagicVar resolves target server, host, domain, swarm, and architecture metadata.
func (s *session) lookupHostlierMagicVar(key string) (config.VarValue, error) {
	switch key {
	case "server":
		name := defaultValue(s.masterProfile, s.flags["server"])
		if name == "" {
			if profiles, err := s.store.List(); err == nil {
				name = profiles.Current
			}
		}
		if name == "" {
			return config.VarValue{}, model.Err("VAR_UNAVAILABLE", "Magic variable hostlier.server requires a selected server profile or --server NAME")
		}
		return config.VarValue{String: name}, nil
	case "host":
		host := s.flags["on"]
		if host == "" && s.flags["server"] == "" {
			if profiles, err := s.store.List(); err == nil {
				host = profiles.CurrentHost
			}
		}
		return config.VarValue{String: defaultValue(host, "local")}, nil
	case "swarm":
		if s.flags["swarm"] == "" {
			return config.VarValue{}, model.Err("VAR_UNAVAILABLE", "Magic variable hostlier.swarm requires --swarm NAME")
		}
		return config.VarValue{String: s.flags["swarm"]}, nil
	case "domain":
		domain, err := s.resolveMagicDomain()
		if err != nil {
			return config.VarValue{}, err
		}
		return config.VarValue{String: domain}, nil
	case "architecture":
		if s.flags["architecture"] != "" {
			return config.VarValue{String: s.flags["architecture"]}, nil
		}
		if s.remote == nil {
			return config.VarValue{}, model.Err("VAR_UNAVAILABLE", "Magic variable hostlier.architecture requires a controller connection or --architecture amd64|arm64")
		}
		arch, err := s.resolveContainerArchitecture("")
		if err != nil {
			return config.VarValue{}, err
		}
		return config.VarValue{String: arch}, nil
	default:
		return config.VarValue{}, model.Err("INVALID_CONFIG", "Unsupported hostlier magic variable: hostlier."+key)
	}
}

// resolveMagicDomain returns an explicit --domain override or queries the controller's primary configured domain once.
func (s *session) resolveMagicDomain() (string, error) {
	state := s.varState()
	if state.hasDom {
		return state.domain, nil
	}
	if s.flags["domain"] != "" {
		domain, err := config.NormalizeDomain(s.flags["domain"])
		if err != nil {
			return "", err
		}
		state.domain = domain
		state.hasDom = true
		return domain, nil
	}
	if s.remote == nil {
		return "", model.Err("VAR_UNAVAILABLE", "Magic variable hostlier.domain requires a controller connection or --domain HOSTNAME")
	}
	var response struct {
		Domains []string `json:"domains"`
	}
	if err := s.request("GET", "/v1/domains", nil, &response); err != nil {
		return "", err
	}
	if len(response.Domains) == 0 {
		return "", model.Err("VAR_UNAVAILABLE", "Controller has no configured domains for hostlier.domain")
	}
	state.domain = response.Domains[0]
	state.hasDom = true
	return state.domain, nil
}
