package config

import (
	"path"
	"strings"

	"hostlier/internal/model"
)

// ValidateFunctionSource checks a local zero-Dockerfile function runtime declaration offline.
func ValidateFunctionSource(src model.FunctionSource) error {
	rt := strings.ToLower(strings.TrimSpace(src.Runtime))
	// Only documented function runtimes are supported.
	switch rt {
	// Native Go and Minion/TypeScript handlers require a project-relative entry path.
	case "go", "minion":
		// Reject missing or escaping entry paths before build execution.
		if !validFunctionEntry(src.Entry) {
			return invalid("source.function.entry must be a project-relative path")
		}
	// Container runtime accepts an optional registry image or local context path.
	case "container":
		// Reject empty or control-character container entries.
		if strings.TrimSpace(src.Entry) == "" || strings.ContainsAny(src.Entry, "\r\n\x00") {
			return invalid("source.function.entry is required for runtime: container")
		}
	// Reject unrecognized function runtimes explicitly.
	default:
		return invalid("source.function.runtime must be go, minion or container")
	}
	return validateContainerArchitecture(src.Architecture)
}

// validFunctionEntry confines local function source paths inside the project directory.
func validFunctionEntry(entry string) bool {
	trimmed := strings.TrimSpace(entry)
	// Reject empty paths, Windows separators and embedded NUL bytes.
	if trimmed == "" || len(trimmed) > 512 || strings.ContainsAny(trimmed, "\\\x00\r\n") {
		return false
	}
	clean := path.Clean(trimmed)
	return !path.IsAbs(clean) && clean != ".." && !strings.HasPrefix(clean, "../") && !strings.HasPrefix(clean, "-")
}

// placeholderFunction validates source.function offline before lowering to a placeholder image.
func placeholderFunction(p *model.Project) error {
	// Non-function sources retain their existing validation paths.
	if p.Source == nil || p.Source.Function == nil {
		return nil
	}
	// Function source declarations belong exclusively to kind: function.
	if p.Kind != model.FunctionKind {
		return invalid("source.function requires kind: function")
	}
	// Mixed sources cannot run competing build or pull pipelines.
	if p.Source.Image != "" || p.Source.Container != nil || p.Source.Workflow != nil || p.Image != "" {
		return invalid("Select only one workload source")
	}
	// Validate runtime, entry path and target architecture without invoking toolchains.
	if err := ValidateFunctionSource(*p.Source.Function); err != nil {
		return err
	}
	p.Source = &model.Source{Image: "hostlier.local/prepared:validation"}
	return nil
}

// validateFunctionProject normalizes and validates a declarative kind: function workload.
func validateFunctionProject(p model.Project) (model.Project, error) {
	// Require schema v2 so function sources and endpoints stay explicit.
	if p.Version != 2 {
		return p, invalid("kind: function requires version 2")
	}
	// Reject stateful, worker, multi-endpoint or incompatible workload declarations.
	if err := rejectDisallowedFunctionFields(p); err != nil {
		return p, err
	}
	var err error
	// Normalize idle timeout, request timeout, gateway auth, endpoint, health and schedule.
	if p, err = normalizeFunctionDefaults(p); err != nil {
		return p, err
	}
	// Reuse the standard v2 workload and shared validators for the lowered HTTP service.
	if p, err = normalizeWorkload(p); err != nil {
		return p, err
	}
	if p.Requests != nil {
		if err = validateRequests(p); err != nil {
			return p, err
		}
	}
	return runProjectValidators(p,
		normalizeFusedConnection, validateManagedConfigs, validateContainerSecurity,
		validateProjectIdentity, normalizeProjectRoute, validateProjectIngressRoute, validateProjectHealth,
		validateProjectResources, validateIdlePolicy, validateProjectLimits,
		validateProjectEnvironment, validateProjectSecrets,
		validateProjectDependencies, validateProjectBindings, validateProjectAccess,
	)
}

// rejectDisallowedFunctionFields enforces the stateless single-endpoint FaaS boundary.
func rejectDisallowedFunctionFields(p model.Project) error {
	// Functions expose one HTTP endpoint and cannot embed cron maps, sidecars or volumes.
	if hasDisallowedFunctionTopology(p) {
		return invalid("kind: function requires a stateless HTTP workload without volumes, sidecars, autoscaling or cron maps")
	}
	// Workers and multi-endpoint maps are outside the FaaS execution model.
	if (p.Workload != "" && p.Workload != "service") || len(p.Endpoints) != 0 || p.PrimaryEndpoint != "" {
		return invalid("kind: function supports a single public HTTP endpoint")
	}
	// Explicit replica counts other than 1 conflict with scale-to-zero ownership.
	if p.Replicas != nil && *p.Replicas != 1 {
		return invalid("kind: function scales between 0 and 1 via idleTimeout")
	}
	// Time zones apply only when a cron schedule is also declared.
	if p.TimeZone != "" && p.Schedule == "" {
		return invalid("timeZone requires schedule")
	}
	return nil
}

// hasDisallowedFunctionTopology reports stateful, multi-container or incompatible workload fields.
func hasDisallowedFunctionTopology(p model.Project) bool {
	return p.HTTP != nil || p.API != nil || len(p.Cron) != 0 || len(p.Sidecars) != 0 || model.HasVolumes(p) || p.Autoscaling != nil || len(p.Exports) != 0 || p.Workflow != nil
}

// normalizeFunctionDefaults applies canonical FaaS defaults before running shared service validators.
func normalizeFunctionDefaults(p model.Project) (model.Project, error) {
	p.Workload = "service"
	var err error
	// Normalize the idle scale-to-zero duration into both idleTimeout and sleepAfter.
	if p, err = normalizeFunctionIdleTimeout(p); err != nil {
		return p, err
	}
	// Normalize invocation timeout bounds.
	if p.TimeoutSeconds, err = normalizeFunctionTimeout(p.TimeoutSeconds); err != nil {
		return p, err
	}
	// Normalize optional gateway authentication settings.
	if p.Auth, err = normalizeFunctionAuth(p.Auth); err != nil {
		return p, err
	}
	// Normalize optional cron schedule trigger via shared helper.
	if err = normalizeOptionalProjectSchedule(&p); err != nil {
		return p, err
	}
	// Normalize single public HTTP endpoint and default readiness probe.
	if p, err = normalizeFunctionEndpoint(p); err != nil {
		return p, err
	}
	return normalizeFunctionHealth(p), nil
}

// normalizeFunctionIdleTimeout reconciles idleTimeout and sleepAfter onto one canonical duration.
func normalizeFunctionIdleTimeout(p model.Project) (model.Project, error) {
	raw := strings.TrimSpace(p.IdleTimeout)
	sleep := strings.TrimSpace(p.SleepAfter)
	// Reject contradictory idle durations when both fields are supplied.
	if raw != "" && sleep != "" && raw != sleep {
		return p, invalid("Specify idleTimeout or matching sleepAfter, not conflicting values")
	}
	// Fall back to sleepAfter or the documented 5m default when idleTimeout is omitted.
	if raw == "" {
		raw = sleep
	}
	// Default idle scale-to-zero window for functions is 5m.
	if raw == "" {
		raw = model.DefaultFunctionIdleTimeout
	}
	after, err := parseIdleDuration(raw, "idleTimeout")
	// Enforce the same 1s..720h bounds as validateIdlePolicy.
	if err != nil {
		return p, err
	}
	p.IdleTimeout = after
	p.SleepAfter = after
	return p, nil
}

// normalizeFunctionTimeout defaults omitted timeouts to 30s and bounds explicit values to 1..300s.
func normalizeFunctionTimeout(seconds int) (int, error) {
	// Default invocation timeout to 30 seconds.
	if seconds == 0 {
		return model.DefaultFunctionTimeoutSeconds, nil
	}
	// Reject negative or unbounded function timeouts.
	if seconds < 1 || seconds > 300 {
		return 0, invalid("timeoutSeconds must be between 1 and 300")
	}
	return seconds, nil
}

// normalizeFunctionAuth validates gateway auth modes (public, bearer, hmac) and secret references.
func normalizeFunctionAuth(auth *model.FunctionAuth) (*model.FunctionAuth, error) {
	// Omitted auth defaults to explicit public mode.
	if auth == nil {
		return nil, nil
	}
	out := *auth
	out.Mode = strings.ToLower(strings.TrimSpace(out.Mode))
	// Treat an empty mode inside an auth block as public.
	if out.Mode == "" {
		out.Mode = "public"
	}
	out.Secret = model.FunctionAuthSecretName(&out)
	out.Header = strings.TrimSpace(out.Header)
	// Validate mode-specific secret and signature header requirements.
	switch out.Mode {
	// Public functions accept no secret or signature header.
	case "public":
		// Reject unused secret or header fields in public mode.
		if out.Secret != "" || out.Header != "" {
			return nil, invalid("auth.mode public does not accept secret or header")
		}
		return &out, nil
	// Bearer and HMAC functions share secret-reference and signature-header validation.
	case "bearer", "hmac":
		secretName, header, err := normalizeSecretAuthFields(out.Mode, out.Secret, out.Header)
		// Reject invalid secret references or header tokens.
		if err != nil {
			return nil, err
		}
		out.Secret, out.Header = secretName, header
		return &out, nil
	// Fail closed on unknown gateway authentication modes.
	default:
		return nil, invalid("auth.mode must be public, bearer or hmac")
	}
}

// normalizeFunctionEndpoint defaults kind: function to a single public HTTP endpoint on port 8080.
func normalizeFunctionEndpoint(p model.Project) (model.Project, error) {
	endpoint := model.Endpoint{Exposure: "public", Port: p.Port, Route: p.Route, Protocol: "http"}
	// Copy explicit endpoint overrides without mutating the caller's pointer.
	if p.Endpoint != nil {
		endpoint = *p.Endpoint
		// Default omitted exposure to public.
		if endpoint.Exposure == "" {
			endpoint.Exposure = "public"
		}
		// Default omitted route to top-level route when present.
		if endpoint.Route == "" && p.Route != "" {
			endpoint.Route = p.Route
		}
		// Default omitted protocol to http so exact paths avoid 308 slash redirects.
		if endpoint.Protocol == "" {
			endpoint.Protocol = "http"
		}
	}
	// Default omitted port to 8080.
	if endpoint.Port == 0 {
		endpoint.Port = model.DefaultFunctionPort
	}
	// Restrict functions to public HTTP listeners compatible with idleGateway.
	if endpoint.Exposure != "public" || endpoint.Protocol != "http" {
		return p, invalid("kind: function requires public exposure and http protocol")
	}
	p.Endpoint = &endpoint
	p.Port, p.Route = endpoint.Port, endpoint.Route
	return p, nil
}

// normalizeFunctionHealth supplies /healthz (or <basePath>/healthz when configured) if omitted.
func normalizeFunctionHealth(p model.Project) model.Project {
	// Preserve any explicit health probe declared by the user.
	if p.Health != nil {
		return p
	}
	healthPath := "/healthz"
	basePath := strings.TrimSpace(p.Env["FUNCTION_BASE_PATH"])
	// Fall back to MINION_BASE_PATH when FUNCTION_BASE_PATH is not set.
	if basePath == "" {
		basePath = strings.TrimSpace(p.Env["MINION_BASE_PATH"])
	}
	// Prefix the default health path when an explicit base path env variable is configured.
	if basePath != "" && basePath != "/" {
		// Ensure a single leading slash and no trailing slash.
		if !strings.HasPrefix(basePath, "/") {
			basePath = "/" + basePath
		}
		healthPath = strings.TrimRight(basePath, "/") + "/healthz"
	}
	p.Health = &model.Health{Path: healthPath}
	return p
}
