package config

import (
	"maps"
	"strings"

	"hostlier/internal/model"
)

// validateWorkflowAppProject validates and normalizes a consolidated kind: workflow deployment.
func validateWorkflowAppProject(p model.Project) (model.Project, error) {
	// Consolidated workflows use the typed v2 schema.
	if p.Version != 2 {
		return p, invalid("kind: workflow requires version 2")
	}
	// Reject container, service, volume, and sidecar fields that do not apply to workflow pods.
	if hasDisallowedWorkflowAppFields(p) {
		return p, invalid("Workflow deployments do not accept container images, commands, endpoints, sidecars, volumes, or service autoscaling")
	}
	// Workflows always bind an installed Go workflow executable.
	if p.Source == nil || p.Source.Workflow == nil {
		return p, invalid("kind: workflow requires source.workflow")
	}
	// Validate optional built-in cron schedule via shared helper.
	if err := normalizeOptionalProjectSchedule(&p); err != nil {
		return p, err
	}
	// Validate optional user-exposed workflow HTTP API.
	if err := validateWorkflowAppAPI(&p); err != nil {
		return p, err
	}
	return finalizeWorkflowAppProject(p)
}

// hasDisallowedWorkflowAppFields prevents mixing service/container fields into a durable workflow.
func hasDisallowedWorkflowAppFields(p model.Project) bool {
	// Permit the mirrored canonical route produced by prior validation of api.route so deployed specs round-trip cleanly.
	if p.API != nil && p.Route != "" {
		if apiRoute, err := ParseRoute(strings.TrimSpace(p.API.Route), nil, ""); err == nil && p.Route == apiRoute.URL {
			p.Route = ""
		}
	}
	// Reject generic service, cron-endpoint, and multi-container declarations.
	if hasDisallowedCronServiceFields(p) || hasDisallowedCronWorkloadFields(p) {
		return true
	}
	// Reject container-specific and function-only fields on durable workflows.
	return hasDisallowedWorkflowContainerFields(p) || hasDisallowedWorkflowFunctionFields(p)
}

// hasDisallowedWorkflowContainerFields rejects container image, command, env, config, and lifecycle fields.
func hasDisallowedWorkflowContainerFields(p model.Project) bool {
	// Durable workflows execute a verified workflow package rather than a container image.
	if p.HTTP != nil || p.Image != "" || len(p.Command) != 0 || len(p.Args) != 0 {
		return true
	}
	return len(p.Env) != 0 || len(p.Configs) != 0 || p.Security != nil || p.Shutdown != nil
}

// hasDisallowedWorkflowFunctionFields rejects FaaS-only auth and idle timeout declarations on workflows.
func hasDisallowedWorkflowFunctionFields(p model.Project) bool {
	return p.Auth != nil || p.IdleTimeout != "" || p.TimeoutSeconds != 0
}

// validateWorkflowAppAPI normalizes an optional user-exposed HTTP API for a durable workflow.
func validateWorkflowAppAPI(p *model.Project) error {
	// API exposure is optional; a workflow may be scheduled-only or SDK/CLI-only.
	if p.API == nil {
		return nil
	}
	api := *p.API
	route, err := ParseRoute(strings.TrimSpace(api.Route), nil, "")
	// Require a canonical HTTPS route owned by an authorized Hostlier domain.
	if err != nil {
		return invalid("Workflow api.route must be a valid HTTPS hostname or path route")
	}
	api.Route = route.URL
	// Cap synchronous HTTP wait durations to keep gateway sockets bounded.
	if api.SyncWaitSeconds < 0 || api.SyncWaitSeconds > 60 {
		return invalid("Workflow api.syncWaitSeconds must be between 0 and 60")
	}
	auth, err := normalizeWorkflowAPIAuth(p, api.Auth)
	// Reject invalid or incomplete auth policies before exposing a public route.
	if err != nil {
		return err
	}
	api.Auth = auth
	p.API = &api
	// Mirror the canonical route onto p.Route so Hostlier route ownership checks cover workflows too.
	p.Route = route.URL
	return nil
}

// normalizeWorkflowAPIAuth validates auth mode and registers referenced Hostlier secrets for revision pinning.
func normalizeWorkflowAPIAuth(p *model.Project, raw *model.WorkflowAPIAuth) (*model.WorkflowAPIAuth, error) {
	// Default to controller-authenticated access when api.auth is omitted (safe by default).
	if raw == nil {
		return &model.WorkflowAPIAuth{Mode: "controller"}, nil
	}
	auth := *raw
	auth.Mode = strings.ToLower(strings.TrimSpace(auth.Mode))
	auth.Secret = strings.TrimSpace(auth.Secret)
	auth.Header = strings.TrimSpace(auth.Header)
	// Validate auth mode and enforce mode-specific secret/header requirements.
	switch auth.Mode {
	// Public and controller-grant modes do not accept a separate secret or HMAC header.
	case "public", "controller":
		// Reject stray secret or signature header declarations on non-secret auth modes.
		if auth.Secret != "" || auth.Header != "" {
			return nil, invalid("Workflow api.auth secret and header require mode bearer or hmac")
		}
		return &auth, nil
	// Bearer and HMAC modes bind a Hostlier secret name and optional signature header.
	case "bearer", "hmac":
		return normalizeWorkflowSecretAuth(p, auth)
	// Reject unknown workflow API auth modes.
	default:
		return nil, invalid("Workflow api.auth.mode must be public, bearer, hmac, or controller")
	}
}

// normalizeWorkflowSecretAuth validates secret references for bearer and HMAC workflow API auth.
func normalizeWorkflowSecretAuth(p *model.Project, auth model.WorkflowAPIAuth) (*model.WorkflowAPIAuth, error) {
	secretName, header, err := normalizeSecretAuthFields(auth.Mode, auth.Secret, auth.Header)
	// Reject invalid secret names or header names before registering secret bindings.
	if err != nil {
		return nil, err
	}
	auth.Secret, auth.Header = secretName, header
	// Register the auth secret in p.Secrets so controller planning pins its exact revision.
	cloned := maps.Clone(p.Secrets)
	// Initialize the secret map when the workflow declares no other secrets.
	if cloned == nil {
		cloned = map[string]string{}
	}
	if existing := strings.TrimPrefix(strings.TrimSpace(cloned["WORKFLOW_API_SECRET"]), "secret://"); existing != "" && existing != secretName {
		return nil, invalid("secrets.WORKFLOW_API_SECRET conflicts with api.auth.secret")
	}
	cloned["WORKFLOW_API_SECRET"] = secretName
	p.Secrets = cloned
	return &auth, nil
}

// finalizeWorkflowAppProject normalizes workflow source, identity, resources, limits, and secrets.
func finalizeWorkflowAppProject(p model.Project) (model.Project, error) {
	// Validate optional request body size limits when declared on the workflow.
	if p.Requests != nil {
		// Propagate invalid request limit configuration before normalizing source.
		if err := validateRequests(p); err != nil {
			return p, err
		}
	}
	var err error
	// Normalize source coordinates and reject unsupported source kinds.
	if p, err = normalizeSource(p); err != nil {
		return p, err
	}
	// Normalize the durable workflow package reference and digest pin.
	if p.Source.Workflow, err = normalizeCronWorkflow(p.Source.Workflow); err != nil {
		return p, err
	}
	return runProjectValidators(p, validateProjectIdentity, validateProjectIngressRoute, validateProjectResources, validateProjectLimits, validateProjectSecrets, validateProjectAccess)
}
