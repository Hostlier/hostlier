package localui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"hostlier/internal/client"
	"hostlier/internal/config"
	"hostlier/internal/model"
)

const (
	workflowBodyLimitBytes = 64 * 1024
	functionBodyLimitBytes = 1024 * 1024
)

// workflowRegisterIntent captures browser input for registering or updating a kind: workflow deployment.
type workflowRegisterIntent struct {
	Name            string `json:"name"`
	Swarm           string `json:"swarm,omitempty"`
	Package         string `json:"package"`
	Digest          string `json:"digest,omitempty"`
	TimeoutSeconds  int    `json:"timeoutSeconds,omitempty"`
	Schedule        string `json:"schedule,omitempty"`
	TimeZone        string `json:"timeZone,omitempty"`
	APIRoute        string `json:"apiRoute,omitempty"`
	AuthMode        string `json:"authMode,omitempty"`
	AuthSecret      string `json:"authSecret,omitempty"`
	AuthHeader      string `json:"authHeader,omitempty"`
	SyncWaitSeconds int    `json:"syncWaitSeconds,omitempty"`
	AllowSignals    bool   `json:"allowSignals,omitempty"`
	AllowCancel     bool   `json:"allowCancel,omitempty"`
	CPU             string `json:"cpu,omitempty"`
	Memory          string `json:"memory,omitempty"`
}

// workflowRunIntent captures browser input for starting one durable workflow execution.
type workflowRunIntent struct {
	Package        string          `json:"package"`
	Digest         string          `json:"digest,omitempty"`
	Input          json.RawMessage `json:"input,omitempty"`
	CPU            string          `json:"cpu,omitempty"`
	Memory         string          `json:"memory,omitempty"`
	TimeoutSeconds int             `json:"timeoutSeconds,omitempty"`
}

// workflowSignalIntent captures a signal name and bounded JSON object payload from the dashboard.
type workflowSignalIntent struct {
	Signal  string          `json:"signal"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// functionRegisterIntent captures browser input for registering or updating a container-backed kind: function.
type functionRegisterIntent struct {
	Name           string            `json:"name"`
	Swarm          string            `json:"swarm,omitempty"`
	Route          string            `json:"route"`
	Image          string            `json:"image"`
	Port           int               `json:"port,omitempty"`
	IdleTimeout    string            `json:"idleTimeout,omitempty"`
	TimeoutSeconds int               `json:"timeoutSeconds,omitempty"`
	AuthMode       string            `json:"authMode,omitempty"`
	AuthSecret     string            `json:"authSecret,omitempty"`
	AuthHeader     string            `json:"authHeader,omitempty"`
	Schedule       string            `json:"schedule,omitempty"`
	TimeZone       string            `json:"timeZone,omitempty"`
	CPU            string            `json:"cpu,omitempty"`
	Memory         string            `json:"memory,omitempty"`
	RequestCPU     string            `json:"requestCpu,omitempty"`
	RequestMemory  string            `json:"requestMemory,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	Secrets        map[string]string `json:"secrets,omitempty"`
}

// resourceEditIntent captures pod resource limits, optional requests, and optional replica overrides.
type resourceEditIntent struct {
	CPU           string `json:"cpu,omitempty"`
	Memory        string `json:"memory,omitempty"`
	RequestCPU    string `json:"requestCpu,omitempty"`
	RequestMemory string `json:"requestMemory,omitempty"`
	ClearRequests bool   `json:"clearRequests,omitempty"`
	Replicas      *int   `json:"replicas,omitempty"`
}

// planReceipt captures only the plan identifier and fingerprint required to propose plan apply.
type planReceipt struct {
	ID          string `json:"id"`
	Fingerprint string `json:"fingerprint"`
}

// installedPackageView captures the verified package name and digest from /v1/packages.
type installedPackageView struct {
	Name   string `json:"name"`
	Digest string `json:"digest"`
}

// deployedAppSpecView captures the desired project specification returned by GET /v1/apps/{name}.
type deployedAppSpecView struct {
	Name string        `json:"name"`
	Spec model.Project `json:"spec"`
}

// workloadActionAPI dispatches workflow, function, and deployment resource actions cleanly.
func (s *Server) workloadActionAPI(r *http.Request, parts []string) (any, bool, error) {
	// Only POST requests mutate or invoke workloads through this boundary.
	if r.Method != "POST" || len(parts) < 3 || parts[0] != "api" {
		return nil, false, nil
	}
	// Route according to the top-level dashboard collection segment.
	switch parts[1] {
	// Handle durable workflow registration, run start, signal delivery, and cancellation.
	case "workflows":
		return s.workflowActionRoute(r, parts)
	// Handle serverless function registration and authenticated live invocation.
	case "functions":
		return s.functionActionRoute(r, parts)
	// Handle pod resource edits on any existing deployed workload.
	case "deployments":
		// Match POST /api/deployments/{name}/resources strictly.
		if len(parts) == 4 && parts[3] == "resources" && validPathSegment(parts[2]) {
			res, err := s.proposeResourceEdit(r, parts[2])
			return res, true, err
		}
		return nil, false, nil
	// Let unrelated routes fall through to the remaining action handlers.
	default:
		return nil, false, nil
	}
}

// workflowActionRoute dispatches workflow-scoped POST actions under /api/workflows.
func (s *Server) workflowActionRoute(r *http.Request, parts []string) (any, bool, error) {
	// Handle collection-level registration and run admission endpoints.
	if len(parts) == 3 {
		// Register or update a consolidated kind: workflow deployment.
		if parts[2] == "register" {
			res, err := s.proposeWorkflowRegister(r)
			return res, true, err
		}
		// Start one durable workflow execution against an installed package.
		if parts[2] == "run" {
			res, err := s.proposeWorkflowRun(r)
			return res, true, err
		}
	}
	// Handle per-run signal delivery and cancellation under /api/workflows/{id}/{action}.
	if len(parts) == 4 && validPathSegment(parts[2]) {
		// Deliver a bounded JSON signal payload to an active or waiting run.
		if parts[3] == "signal" {
			res, err := s.proposeWorkflowSignal(r, parts[2])
			return res, true, err
		}
		// Cancel an active or waiting run.
		if parts[3] == "cancel" {
			res, err := s.proposeWorkflowCancel(r, parts[2])
			return res, true, err
		}
	}
	return nil, false, nil
}

// functionActionRoute dispatches function-scoped POST actions under /api/functions.
func (s *Server) functionActionRoute(r *http.Request, parts []string) (any, bool, error) {
	// Register or update a container-backed kind: function deployment.
	if len(parts) == 3 && parts[2] == "register" {
		res, err := s.proposeFunctionRegister(r)
		return res, true, err
	}
	// Invoke an already-approved function directly through the authenticated controller relay.
	if len(parts) == 4 && parts[3] == "invoke" && validPathSegment(parts[2]) {
		res, err := s.invokeFunctionDirect(r, parts[2])
		return res, true, err
	}
	return nil, false, nil
}

// proposePlanAndApply validates a project spec, creates a controller plan, and proposes passkey-approved apply.
func (s *Server) proposePlanAndApply(r *http.Request, spec model.Project, action string) (any, error) {
	validated, err := config.ValidateProject(spec)
	// Reject invalid specifications locally before asking the controller to allocate a plan.
	if err != nil {
		return nil, err
	}
	var plan planReceipt
	body := map[string]any{"spec": validated}
	// Include explicit action intent when scaling or updating an existing deployment.
	if action != "" {
		body["action"] = action
	}
	// Plan creation is inert and resolves pinned digests, routes, and secret revisions.
	if err := s.remote.Request(r.Context(), "POST", "/v1/plans", body, &plan); err != nil {
		return nil, err
	}
	// Require a canonical plan ID and fingerprint before proposing apply.
	if plan.ID == "" || plan.Fingerprint == "" {
		return nil, model.Err("EVENT_PROTOCOL", "Controller returned an incomplete deployment plan")
	}
	apply := map[string]any{
		"method": "POST",
		"path":   "/v1/plans/" + url.PathEscape(plan.ID) + "/apply",
		"body":   map[string]any{"approved": true, "fingerprint": plan.Fingerprint, "requestId": client.RequestID()},
	}
	return s.submitApproval(r, apply)
}

// proposeWorkflowRegister builds a validated kind: workflow project and proposes passkey-approved apply.
func (s *Server) proposeWorkflowRegister(r *http.Request) (any, error) {
	var intent workflowRegisterIntent
	// Reject malformed or unknown fields before constructing a project specification.
	if err := decodeStrictJSON(r, &intent, "Expected a valid workflow registration request"); err != nil {
		return nil, err
	}
	spec := buildWorkflowProject(intent)
	return s.proposePlanAndApply(r, spec, "")
}

// normalizeWorkflowDigest trims whitespace and strips an optional sha256: prefix.
func normalizeWorkflowDigest(raw string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(raw)), "sha256:")
}

// buildWorkflowProject converts browser workflow registration fields into a version-2 kind: workflow Project.
func buildWorkflowProject(intent workflowRegisterIntent) model.Project {
	spec := model.Project{
		Version:  2,
		Kind:     model.WorkflowKind,
		Name:     strings.TrimSpace(intent.Name),
		Swarm:    strings.TrimSpace(intent.Swarm),
		Schedule: strings.TrimSpace(intent.Schedule),
		TimeZone: strings.TrimSpace(intent.TimeZone),
		Source: &model.Source{
			Workflow: &model.CronWorkflow{
				Package:        strings.TrimSpace(intent.Package),
				Digest:         normalizeWorkflowDigest(intent.Digest),
				TimeoutSeconds: intent.TimeoutSeconds,
			},
		},
	}
	// Attach optional pod CPU/memory limits when provided by the caller.
	if limits := buildLimits(intent.CPU, intent.Memory); limits != nil {
		spec.Resources = limits
	}
	// Attach optional user-exposed HTTP API configuration when a route is declared.
	if route := strings.TrimSpace(intent.APIRoute); route != "" {
		spec.API = &model.WorkflowAPI{
			Route:           route,
			Auth:            buildGatewayAuth(intent.AuthMode, intent.AuthSecret, intent.AuthHeader),
			SyncWaitSeconds: intent.SyncWaitSeconds,
			AllowSignals:    intent.AllowSignals,
			AllowCancel:     intent.AllowCancel,
		}
	}
	return spec
}

// proposeFunctionRegister builds a validated kind: function project and proposes passkey-approved apply.
func (s *Server) proposeFunctionRegister(r *http.Request) (any, error) {
	var intent functionRegisterIntent
	// Reject malformed or unknown fields before constructing a function specification.
	if err := decodeBoundedJSON(r, 16*1024, &intent, "Expected a valid function registration request"); err != nil {
		return nil, err
	}
	spec := buildFunctionProject(intent)
	return s.proposePlanAndApply(r, spec, "")
}

// buildFunctionProject converts browser function registration fields into a version-2 kind: function Project.
func buildFunctionProject(intent functionRegisterIntent) model.Project {
	spec := model.Project{
		Version:        2,
		Kind:           model.FunctionKind,
		Name:           strings.TrimSpace(intent.Name),
		Swarm:          strings.TrimSpace(intent.Swarm),
		Route:          strings.TrimSpace(intent.Route),
		Port:           intent.Port,
		IdleTimeout:    strings.TrimSpace(intent.IdleTimeout),
		TimeoutSeconds: intent.TimeoutSeconds,
		Schedule:       strings.TrimSpace(intent.Schedule),
		TimeZone:       strings.TrimSpace(intent.TimeZone),
		Auth:           buildGatewayAuth(intent.AuthMode, intent.AuthSecret, intent.AuthHeader),
		Resources:      buildLimits(intent.CPU, intent.Memory),
		Requests:       buildLimits(intent.RequestCPU, intent.RequestMemory),
		Env:            intent.Env,
		Secrets:        intent.Secrets,
	}
	// Bind container image functions through the v2 source.image field.
	if img := strings.TrimSpace(intent.Image); img != "" {
		spec.Source = &model.Source{Image: img}
	}
	return spec
}

// buildLimits constructs a Limits struct only when at least one CPU or memory value is nonempty.
func buildLimits(cpu, memory string) *model.Limits {
	c, m := strings.TrimSpace(cpu), strings.TrimSpace(memory)
	// Leave resource pointers nil when neither limit is set so controller defaults apply.
	if c == "" && m == "" {
		return nil
	}
	return &model.Limits{CPU: c, Memory: m}
}

// buildGatewayAuth builds a FunctionAuth/WorkflowAPIAuth block when an auth mode is supplied.
func buildGatewayAuth(mode, secret, header string) *model.FunctionAuth {
	m := strings.TrimSpace(mode)
	// Omitting auth mode lets workload validation apply its own safe default.
	if m == "" {
		return nil
	}
	return &model.FunctionAuth{
		Mode:   m,
		Secret: strings.TrimSpace(secret),
		Header: strings.TrimSpace(header),
	}
}

// proposeWorkflowRun resolves any omitted package digest and submits a passkey-approved workflow run request.
func (s *Server) proposeWorkflowRun(r *http.Request) (any, error) {
	var intent workflowRunIntent
	// Allow bounded JSON workflow input up to 64 KiB plus metadata overhead.
	if err := decodeBoundedJSON(r, workflowBodyLimitBytes+4096, &intent, "Expected a valid workflow run request"); err != nil {
		return nil, err
	}
	pkg := strings.TrimSpace(intent.Package)
	// Require an explicit installed package name before resolving or running.
	if !validPathSegment(pkg) {
		return nil, model.Err("INVALID_REQUEST", "Select an installed workflow package")
	}
	digest, err := s.resolvePackageDigest(r.Context(), pkg, strings.TrimSpace(intent.Digest))
	// Require an exact pinned digest so human review binds the executable bytes.
	if err != nil {
		return nil, err
	}
	input, err := normalizeWorkflowPayload(intent.Input, false)
	// Reject malformed or oversized JSON input payloads before requesting approval.
	if err != nil {
		return nil, err
	}
	body := map[string]any{"requestId": client.RequestID(), "package": pkg, "digest": digest, "input": input}
	// Pass optional per-run CPU, memory, and timeout overrides when provided.
	if cpu := strings.TrimSpace(intent.CPU); cpu != "" {
		body["cpu"] = cpu
	}
	// Pass optional per-run memory override when provided.
	if mem := strings.TrimSpace(intent.Memory); mem != "" {
		body["memory"] = mem
	}
	// Pass optional per-run timeout override when positive.
	if intent.TimeoutSeconds > 0 {
		body["timeoutSeconds"] = intent.TimeoutSeconds
	}
	return s.submitApproval(r, map[string]any{"method": "POST", "path": "/v1/workflow-runs", "body": body})
}

// resolvePackageDigest returns supplied if nonempty, otherwise looks up the installed package's digest.
func (s *Server) resolvePackageDigest(ctx context.Context, pkg, supplied string) (string, error) {
	// Respect an explicit pinned digest chosen from the package inventory.
	if normalized := normalizeWorkflowDigest(supplied); normalized != "" {
		return normalized, nil
	}
	var packages []installedPackageView
	// Read installed packages to resolve the exact digest for human approval review.
	if err := s.remote.Request(ctx, "GET", "/v1/packages", nil, &packages); err != nil {
		return "", err
	}
	// Match the requested package name against installed packages.
	for _, item := range packages {
		// Return the exact installed digest when found.
		if item.Name == pkg && item.Digest != "" {
			return normalizeWorkflowDigest(item.Digest), nil
		}
	}
	return "", model.Err("NOT_FOUND", "Installed workflow package not found")
}

// proposeWorkflowSignal proposes delivering a bounded JSON object payload to a durable workflow run.
func (s *Server) proposeWorkflowSignal(r *http.Request, runID string) (any, error) {
	var intent workflowSignalIntent
	// Allow bounded JSON signal payloads up to 64 KiB plus envelope fields.
	if err := decodeBoundedJSON(r, workflowBodyLimitBytes+4096, &intent, "Expected a signal name and JSON payload"); err != nil {
		return nil, err
	}
	sig := strings.TrimSpace(intent.Signal)
	// Require a safe portable signal identifier before constructing the controller path.
	if !validPathSegment(sig) {
		return nil, model.Err("INVALID_REQUEST", "Enter a valid signal name")
	}
	payload, err := normalizeWorkflowPayload(intent.Payload, true)
	// Human approval review requires a valid JSON object payload for signal mutations.
	if err != nil {
		return nil, err
	}
	path := "/v1/workflow-runs/" + url.PathEscape(runID) + "/signal/" + url.PathEscape(sig)
	return s.submitApproval(r, map[string]any{"method": "POST", "path": path, "body": payload})
}

// proposeWorkflowCancel proposes cancelling an active or waiting durable workflow run.
func (s *Server) proposeWorkflowCancel(r *http.Request, runID string) (any, error) {
	path := "/v1/workflow-runs/" + url.PathEscape(runID) + "/cancel"
	return s.submitApproval(r, map[string]any{"method": "POST", "path": path, "body": map[string]any{}})
}

// invokeFunctionDirect relays an authenticated runtime test invocation to an already-approved function.
func (s *Server) invokeFunctionDirect(r *http.Request, name string) (any, error) {
	var input model.FunctionInvokeRequest
	// Bound function invocation payloads to match the controller's 1 MiB invoke limit.
	if err := decodeBoundedJSON(r, functionBodyLimitBytes+8192, &input, "Expected a valid function invoke request"); err != nil {
		return nil, err
	}
	var response model.FunctionInvokeResponse
	path := "/v1/functions/" + url.PathEscape(name) + "/invoke"
	// Forward directly to the authenticated controller invoke endpoint.
	if err := s.remote.Request(r.Context(), "POST", path, input, &response); err != nil {
		return nil, err
	}
	return response, nil
}

// proposeResourceEdit patches pod CPU/memory limits, requests, and optional replicas on a deployed app.
func (s *Server) proposeResourceEdit(r *http.Request, name string) (any, error) {
	var intent resourceEditIntent
	// Reject malformed or unknown fields before fetching current desired state.
	if err := decodeStrictJSON(r, &intent, "Expected valid pod resource settings"); err != nil {
		return nil, err
	}
	var current deployedAppSpecView
	// Read the server's current desired specification so unrelated fields stay intact.
	if err := s.remote.Request(r.Context(), "GET", "/v1/apps/"+url.PathEscape(name), nil, &current); err != nil {
		return nil, err
	}
	updated, err := applyResourceEdit(current.Spec, intent)
	// Reject invalid resource combinations before creating a controller plan.
	if err != nil {
		return nil, err
	}
	return s.proposePlanAndApply(r, updated, "scale")
}

// applyResourceEdit applies pod resource overrides onto a copy of the deployed Project spec.
func applyResourceEdit(spec model.Project, intent resourceEditIntent) (model.Project, error) {
	// Memory exports and HTTP cron jobs run no application pod.
	if spec.Kind == "memory" || (spec.Kind == model.CronKind && spec.HTTP != nil) {
		return spec, model.Err("INVALID_REQUEST", "This workload does not run a pod with editable resources")
	}
	applyResourceLimits(&spec, intent)
	applyResourceRequests(&spec, intent)
	// Apply explicit replica count only for standard container services.
	if intent.Replicas != nil {
		// Functions, workflows, and cron jobs manage execution concurrency independently of replicas.
		if spec.Kind != "" {
			return spec, model.Err("INVALID_REQUEST", "Replicas can only be edited on standard services")
		}
		// Manual replica edits supersede automatic replica ownership, matching hostlier scale.
		spec.SleepAfter = ""
		spec.Autoscaling = nil
		count := *intent.Replicas
		spec.Replicas = &count
	}
	return spec, nil
}

// applyResourceLimits updates CPU and memory limits while preserving untouched limit fields.
func applyResourceLimits(spec *model.Project, intent resourceEditIntent) {
	cpu, mem := strings.TrimSpace(intent.CPU), strings.TrimSpace(intent.Memory)
	// Keep existing limits untouched when neither CPU nor memory limit was submitted.
	if cpu == "" && mem == "" {
		return
	}
	limits := model.Limits{}
	// Copy existing limits so editing only CPU preserves existing Memory and vice versa.
	if spec.Resources != nil {
		limits = *spec.Resources
	}
	// Replace CPU limit when explicitly supplied.
	if cpu != "" {
		limits.CPU = cpu
	}
	// Replace memory limit when explicitly supplied.
	if mem != "" {
		limits.Memory = mem
	}
	spec.Resources = &limits
}

// applyResourceRequests updates or clears optional K3s pod CPU/memory requests.
func applyResourceRequests(spec *model.Project, intent resourceEditIntent) {
	// Allow explicitly clearing custom pod requests to return to controller defaults.
	if intent.ClearRequests {
		spec.Requests = nil
		return
	}
	cpu, mem := strings.TrimSpace(intent.RequestCPU), strings.TrimSpace(intent.RequestMemory)
	// Keep existing requests untouched when neither request field was submitted.
	if cpu == "" && mem == "" {
		return
	}
	reqs := model.Limits{}
	// Copy existing requests so editing one preserves the other.
	if spec.Requests != nil {
		reqs = *spec.Requests
	}
	// Replace CPU request when supplied.
	if cpu != "" {
		reqs.CPU = cpu
	}
	// Replace memory request when supplied.
	if mem != "" {
		reqs.Memory = mem
	}
	spec.Requests = &reqs
}

// normalizeWorkflowPayload defaults empty payloads to {} and verifies bounded JSON syntax.
func normalizeWorkflowPayload(raw json.RawMessage, requireObject bool) (json.RawMessage, error) {
	trimmed := strings.TrimSpace(string(raw))
	// Default blank inputs to an empty JSON object.
	if trimmed == "" {
		return json.RawMessage(`{}`), nil
	}
	out := json.RawMessage(trimmed)
	// Enforce the controller's 64 KiB JSON payload limit.
	if len(out) >= workflowBodyLimitBytes || !json.Valid(out) {
		return nil, model.Err("INVALID_REQUEST", "Payload must be valid JSON smaller than 64 KiB")
	}
	// Approval-reviewed signal bodies must be JSON objects.
	if requireObject && !strings.HasPrefix(trimmed, "{") {
		return nil, model.Err("INVALID_REQUEST", "Signal payload must be a JSON object")
	}
	return out, nil
}
