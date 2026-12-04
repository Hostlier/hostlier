package config

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"hostlier/internal/fleet"
	"hostlier/internal/model"
)

var backupDestRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// ParseBackupInterval validates an auto-backup cadence between 1 hour and 31 days.
func ParseBackupInterval(raw string) (time.Duration, error) {
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || d < time.Hour || d > 31*24*time.Hour {
		return 0, invalid("Auto-backup interval must be a duration between 1h and 744h (31 days)")
	}
	return d, nil
}

func validateDependencyBackup(engine string, b model.DependencyBackup) error {
	if engine == "neo4j" {
		return invalid("Auto-backup is not supported for active Neo4j dependencies (Neo4j Community requires offline detached maintenance)")
	}
	return validateVolumeBackup(b)
}

func validateVolumeBackup(b model.DependencyBackup) error {
	if _, err := ParseBackupInterval(b.Every); err != nil {
		return err
	}
	if b.Retain < 1 || b.Retain > 100 {
		return invalid("Auto-backup retain count must be between 1 and 100")
	}
	if b.Destination != "" && !backupDestRE.MatchString(b.Destination) {
		return invalid("Invalid auto-backup destination identifier")
	}
	return nil
}

// validateProjectIdentity validates schema version, application name, image syntax and TCP port.
func validateProjectIdentity(p model.Project) (model.Project, error) {
	// Keep application schema migrations explicit.
	if p.Version != 1 && p.Version != 2 {
		return p, invalid("Unsupported project configuration version")
	}
	// Restrict application names to portable owned-resource identifiers.
	if !nameRE.MatchString(p.Name) {
		return p, invalid("Application name must be lowercase with letters, digits, and hyphens")
	}
	// Bound image references and exclude shell or URL metacharacters.
	if !validProjectImage(p) {
		return p, invalid("Invalid image reference")
	}
	// Require a usable TCP application port.
	if requiresProjectPort(p) {
		return p, invalid("Application port must be between 1 and 65535")
	}
	return p, nil
}

// validProjectImage skips container image validation for controller-managed cron and workflow targets.
func validProjectImage(p model.Project) bool {
	if model.IsControllerCron(p) || model.IsWorkflowApp(p) {
		return true
	}
	return len(p.Image) <= 512 && imageRE.MatchString(p.Image)
}

// requiresProjectPort checks TCP port bounds for request-serving workloads.
func requiresProjectPort(p model.Project) bool {
	if p.Workload == "worker" || p.Kind == model.CronKind || p.Kind == model.WorkflowKind {
		return false
	}
	return p.Port < 1 || p.Port > 65535
}

// normalizeProjectRoute canonicalizes explicit routes and checks prefix stripping.
func normalizeProjectRoute(p model.Project) (model.Project, error) {
	// Normalize only explicitly supplied routes; planning may supply an absent route later.
	if p.Route != "" {
		r, err := ParseRoute(p.Route, nil, "")
		// Preserve route validation errors before rewriting the project URL.
		if err != nil {
			return p, err
		}
		p.Route = strings.TrimPrefix(r.URL, "https://")
		// A root route has no nonempty prefix to strip.
		if p.Proxy != nil && p.Proxy.StripPrefix && r.Path == "/" {
			return p, invalid("Prefix stripping requires a non-root route path")
		}
	}
	return p, nil
}

// validateProjectOn normalizes the optional default target host and rejects unsupported kinds or sidecar overrides.
func validateProjectOn(p model.Project) (model.Project, error) {
	p.On = strings.TrimSpace(p.On)
	if p.On != "" {
		if p.Kind == "memory" {
			return p, invalid("on is not supported on kind: memory")
		}
		if !fleet.ValidHostName(p.On) {
			return p, invalid("on must be 'local' or a lowercase host name with letters, digits and hyphens")
		}
	}
	for _, sidecar := range p.Sidecars {
		if strings.TrimSpace(sidecar.On) != "" {
			return p, invalid("Sidecars inherit the application's target host")
		}
	}
	return p, nil
}

// validateProjectIngress normalizes ingress.mode and rejects unsupported workload kinds.
func validateProjectIngress(p model.Project) (model.Project, error) {
	if p.Ingress == nil {
		return p, nil
	}
	switch strings.ToLower(strings.TrimSpace(p.Ingress.Mode)) {
	case "", model.IngressModeDirect:
		p.Ingress = &model.Ingress{Mode: model.IngressModeDirect}
		return p, nil
	case model.IngressModeRelay:
		if p.Kind != "" && p.Kind != model.FunctionKind && p.Kind != model.WorkflowKind {
			return p, invalid("ingress.mode relay is not supported on kind: " + p.Kind)
		}
		p.Ingress = &model.Ingress{Mode: model.IngressModeRelay}
		return p, nil
	default:
		return p, invalid("ingress.mode must be direct or relay")
	}
}

// validateProjectIngressRoute ensures relayed ingress always targets at least one routed public endpoint.
func validateProjectIngressRoute(p model.Project) (model.Project, error) {
	if !model.Relayed(p) {
		return p, nil
	}
	if model.Public(p) {
		for _, ep := range model.EndpointProjects(p) {
			if strings.TrimSpace(ep.Route) != "" {
				return p, nil
			}
		}
	}
	return p, invalid("ingress.mode relay requires a public route")
}

// validateProjectHealth bounds optional HTTP probe paths and readiness timeouts.
func validateProjectHealth(p model.Project) (model.Project, error) {
	// Validate health settings only when the optional probe is declared.
	if p.Health != nil && len(p.Health.Exec) == 0 {
		// Bound readiness timeouts and exclude ambiguous probe path delimiters.
		if !strings.HasPrefix(p.Health.Path, "/") || strings.ContainsAny(p.Health.Path, " \t\r\n\\?#") || p.Health.TimeoutSeconds < 0 || p.Health.TimeoutSeconds > 600 {
			return p, invalid("Invalid health path or timeout")
		}
	}
	return p, nil
}

// validateProjectResources checks CPU precision and positive representable memory quantities.
func validateProjectResources(p model.Project) (model.Project, error) {
	// Validate scheduling and storage concurrency independently of resource limits.
	if err := validateReplicaCount(p); err != nil {
		return p, err
	}
	// Apply CPU and memory constraints only when resource limits are declared.
	if p.Resources != nil {
		// An omitted CPU limit retains backend defaults.
		if p.Resources.CPU != "" {
			cpu, err := strconv.ParseFloat(p.Resources.CPU, 64)
			// Require finite CPU values expressible at the shared millicore precision.
			if err != nil || !(cpu >= 0.001 && cpu <= 1024) || math.Abs(math.Round(cpu*1000)-cpu*1000) > 0.000001 {
				return p, invalid("CPU must be 0.001 to 1024 cores in increments of 0.001")
			}
		}
		// Require a positive memory quantity that cannot overflow backend byte counts.
		if p.Resources.Memory != "" && !ValidSize(p.Resources.Memory) {
			return p, invalid("Memory must use a positive quantity such as 512Mi")
		}
	}
	return p, nil
}

// validateProjectLimits bounds every independent project configuration collection.
func validateProjectLimits(p model.Project) (model.Project, error) {
	// Bound each independently user-controlled configuration collection.
	if len(p.Env) > 128 || len(p.Secrets) > 128 || len(p.Volumes) > 128 || len(p.Dependencies) > 128 || len(p.Bindings) > 128 {
		return p, invalid("Too many configuration entries")
	}
	return p, nil
}

// validateProjectEnvironment validates literal environment entries and excludes secret collisions.
func validateProjectEnvironment(p model.Project) (model.Project, error) {
	// Validate literal environment values before checking secret-name collisions.
	for key, value := range p.Env {
		// Exclude invalid names, oversized values and embedded NUL bytes.
		if !envRE.MatchString(key) || len(value) > 65536 || strings.ContainsRune(value, 0) {
			return p, invalid("Invalid environment name or value")
		}
		// A variable cannot resolve from both a literal value and a secret.
		if _, exists := p.Secrets[key]; exists {
			return p, invalid("Environment name cannot also reference a secret")
		}
	}
	return p, nil
}

// validateProjectSecrets validates environment destinations and secret-reference identifiers.
func validateProjectSecrets(p model.Project) (model.Project, error) {
	// Validate each secret reference without looking up secret values.
	for key, value := range p.Secrets {
		// Require portable environment identifiers and bounded secret names.
		if !envRE.MatchString(key) || !secretRE.MatchString(value) {
			return p, invalid("Invalid secret binding")
		}
	}
	return p, nil
}

// validateProjectVolumes checks persistent storage declarations and unique normalized mounts.
func validateProjectVolumes(p model.Project) (model.Project, error) {
	mounts := map[string]bool{}
	// Track mount destinations while validating each named persistent volume.
	for key, v := range p.Volumes {
		// Reject invalid volume identifiers, quantities and mount syntax.
		if invalidVolume(key, v) {
			return p, invalid("Invalid volume name, size, or mount")
		}
		if v.Backup != nil {
			if err := validateVolumeBackup(*v.Backup); err != nil {
				return p, err
			}
		}
		// Inspect mount components before accepting the destination.
		for _, part := range strings.Split(v.Mount, "/") {
			// Reject path aliases that can name the same mount in different ways.
			if part == "." || part == ".." {
				return p, invalid("Volume mount must be normalized")
			}
		}
		// Prevent two volumes from claiming the same container path.
		if mounts[v.Mount] {
			return p, invalid("Duplicate volume mount")
		}
		mounts[v.Mount] = true
	}
	return p, nil
}

// validateProjectDependencies enforces supported engines and source-specific reference fields.
func validateProjectDependencies(p model.Project) (model.Project, error) {
	// Validate each dependency's identity before interpreting its source mode.
	for key, d := range p.Dependencies {
		// Limit dependencies to the supported named database engines.
		if !validDependencyIdentity(key, d.Type) {
			return p, invalid("Unsupported dependency engine or name")
		}
		// Provisioned resources and existing references have distinct required fields.
		switch d.Source {
		// A new dependency declares storage rather than an existing instance.
		case "provision":
			// Require storage and reject a conflicting instance reference.
			if !ValidSize(d.Storage) || d.Instance != "" {
				return p, invalid("Provisioned dependency requires storage")
			}
			if d.Backup != nil {
				if err := validateDependencyBackup(d.Type, *d.Backup); err != nil {
					return p, err
				}
			}
		// An existing dependency supplies an instance rather than a new storage request.
		case "existing":
			// Require a valid reference and reject provisioning-only storage.
			if !nameRE.MatchString(d.Instance) || d.Storage != "" {
				return p, invalid("Existing dependency requires an instance reference")
			}
			if d.Backup != nil {
				return p, invalid("Auto-backup is only supported on provisioned service-owned databases")
			}
		// Reject unrecognized dependency source modes.
		default:
			return p, invalid("Unsupported dependency source")
		}
	}
	return p, nil
}

// validateProjectBindings resolves distinct environment destinations against declared dependency outputs.
func validateProjectBindings(p model.Project) (model.Project, error) {
	// Resolve each binding against declared dependencies and distinct environment names.
	for key, ref := range p.Bindings {
		// Application and sidecar endpoints use their own reference contract.
		if endpointBinding(p, ref) {
			// Reject collisions even when no database output is involved.
			if invalidEndpointDestination(p, key) {
				return p, invalid("Invalid endpoint binding destination")
			}
			continue
		}
		ref = strings.TrimPrefix(ref, "dependencies.")
		dep, output, ok := strings.Cut(ref, ".")
		d, exists := p.Dependencies[dep]
		_, literal := p.Env[key]
		_, secret := p.Secrets[key]
		// Reject malformed references and literal or secret environment collisions.
		if !envRE.MatchString(key) || !ok || !exists || literal || secret {
			return p, invalid("Binding must reference a declared dependency and a distinct environment name")
		}
		// Check the selected engine's public output contract.
		if err := validateDependencyOutput(d.Type, output); err != nil {
			return p, err
		}
	}
	return p, nil
}

// invalidVolume rejects unsupported storage quantities and ambiguous mount syntax.
func invalidVolume(key string, v model.Volume) bool {
	return !nameRE.MatchString(key) || !ValidSize(v.Size) || !pathRE.MatchString(v.Mount) || v.Mount == "/" || strings.HasSuffix(v.Mount, "/") || strings.Contains(v.Mount, "//")
}

// validDependencyIdentity accepts named dependencies backed by supported engines.
func validDependencyIdentity(key, engine string) bool {
	return nameRE.MatchString(key) && (engine == "postgres" || engine == "redis" || engine == "neo4j")
}

// validateDependencyOutput checks the public output contract of each engine.
func validateDependencyOutput(engine, output string) error {
	// Neo4j exposes a URI and separate credential fields.
	if engine == "neo4j" {
		// Reject outputs that the Neo4j connection contract does not supply.
		if output != "uri" && output != "username" && output != "password" {
			return invalid("Unknown Neo4j output")
		}
	} else if output != "url" { // PostgreSQL and Redis each expose a single connection URL.
		return invalid("Unknown dependency output")
	}
	return nil
}

// validateReplicaCount rejects invalid scheduling and unsafe persistent concurrency.
func validateReplicaCount(p model.Project) error {
	// Reject negative replica counts before runtime planning.
	if model.DesiredReplicas(p) < 0 {
		return invalid("Replicas must be zero or greater")
	}
	// Reject persistent multi-writer layouts without an explicit concurrency adapter.
	if model.DesiredReplicas(p) > 1 && model.HasVolumes(p) {
		return invalid("Persistent volumes support only one replica")
	}

	return nil
}

// invalidEndpointDestination forbids overwriting literal or secret values with a URL binding.
func invalidEndpointDestination(p model.Project, key string) bool {
	_, literal := p.Env[key]
	_, secret := p.Secrets[key]
	return !envRE.MatchString(key) || literal || secret
}

// endpointBinding limits the extended reference grammar to version two projects.
func endpointBinding(p model.Project, ref string) bool { return p.Version == 2 && workloadBinding(ref) }
