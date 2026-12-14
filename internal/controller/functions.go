package controller

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"regexp"
	"strings"
	"time"

	"hostlier/internal/model"
	"hostlier/internal/store"
)

const (
	// maxFunctionInvokeBodyBytes limits direct controller invoke payloads to 1 MiB.
	maxFunctionInvokeBodyBytes = 1 << 20
	// functionCronSecretEnvKey is the placeholder key interpolated by HTTP cron ticks.
	functionCronSecretEnvKey = "HOSTLIER_FUNCTION_AUTH_SECRET"
)

var functionHeaderNameRE = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// functionSummary is the public, non-secret inventory record returned by GET /v1/functions.
type functionSummary struct {
	Name           string `json:"name"`
	Status         string `json:"status"`
	URL            string `json:"url"`
	IdleTimeout    string `json:"idleTimeout,omitempty"`
	AuthMode       string `json:"authMode"`
	Schedule       string `json:"schedule,omitempty"`
	TimeZone       string `json:"timeZone,omitempty"`
	TimeoutSeconds int    `json:"timeoutSeconds,omitempty"`
	Revision       string `json:"revision,omitempty"`
	SwarmID        string `json:"swarmId,omitempty"`
}

// apiFunctions handles GET /v1/functions and POST /v1/functions/{name}/invoke.
func (c *Controller) apiFunctions(r *http.Request, p []string, actor string) (any, error) {
	// List deployed kind: function workloads visible to the authenticated actor.
	if matches(r, p, http.MethodGet, 2, "") {
		return c.listFunctions(r, actor)
	}
	// Invoke one deployed function over its private runtime upstream, waking if asleep.
	if matches(r, p, http.MethodPost, 4, "invoke") {
		return c.invokeFunction(r, p[2], actor)
	}
	return endpointNotFound()
}

// listFunctions returns deployed kind: function summaries filtered to the caller's authorized scope.
func (c *Controller) listFunctions(r *http.Request, actor string) (any, error) {
	query := store.CollectionQuery{}
	// Hide deleted functions by default unless the caller asks for retained records.
	if r.URL.Query().Get("includeDeleted") != "true" {
		query.ExcludeStatus = "deleted"
	}
	apps, err := collectionValues[*Application](r.Context(), c.store, "applications", query)
	// Propagate store listing errors cleanly.
	if err != nil {
		return nil, err
	}
	visible := c.filterAppsForActor(actor, apps)
	summaries := make([]functionSummary, 0, len(visible))
	// Emit only kind: function workloads with non-secret metadata.
	for _, app := range visible {
		// Skip ordinary services, crons and memory exports.
		if !model.IsFunction(app.Spec) {
			continue
		}
		summaries = append(summaries, summarizeFunction(app))
	}
	return map[string]any{"functions": summaries}, nil
}

// summarizeFunction extracts public metadata for one deployed function without exposing secrets.
func summarizeFunction(app *Application) functionSummary {
	authMode := "public"
	// Report only the auth mode name, never secret names or values.
	if app.Spec.Auth != nil && app.Spec.Auth.Mode != "" {
		authMode = app.Spec.Auth.Mode
	}
	idle := app.Spec.IdleTimeout
	// Fall back to SleepAfter if IdleTimeout was omitted on a legacy record.
	if idle == "" {
		idle = app.Spec.SleepAfter
	}
	return functionSummary{
		Name:           app.Name,
		Status:         app.Status,
		URL:            app.URL,
		IdleTimeout:    idle,
		AuthMode:       authMode,
		Schedule:       app.Spec.Schedule,
		TimeZone:       app.Spec.TimeZone,
		TimeoutSeconds: app.Spec.TimeoutSeconds,
		Revision:       app.Revision,
		SwarmID:        app.SwarmID,
	}
}

// invokeFunction validates caller visibility and payload, then invokes the runtime outside c.mu.
func (c *Controller) invokeFunction(r *http.Request, name, actor string) (any, error) {
	app := c.state.Applications[name]
	// Hide missing, deleted, non-function or out-of-scope workloads behind NOT_FOUND.
	if app == nil || app.Status == "deleted" || !model.IsFunction(app.Spec) || !c.swarmAppVisible(actor, c.appSwarmID(app.Name), app.Name) {
		return nil, model.Err("NOT_FOUND", "Function not found")
	}
	// Reject invocations against manually stopped functions.
	if app.Status != "running" {
		return nil, model.Err("FUNCTION_UNAVAILABLE", "Function is not running")
	}
	invoker, ok := c.opts.Runtime.(model.FunctionRuntime)
	// Require a runtime implementation that supports loopback function invocation.
	if !ok {
		return nil, model.Err("CONTROLLER_MODE", "Runtime does not support direct function invocation")
	}
	input, err := decodeFunctionInvokeRequest(r)
	// Reject malformed invoke payloads before releasing the state lock.
	if err != nil {
		return nil, err
	}
	timeout := functionInvokeTimeout(app.Spec)
	appName := app.Name
	secretBlobs, workflowRecords := c.snapshotRedactionSources()
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	resp, invokeErr := invoker.InvokeFunction(ctx, appName, input)
	cancel()
	// Redact leaked secrets outside c.mu so concurrent invocations do not serialize on decryption.
	if invokeErr == nil {
		resp = c.redactFunctionResponseUnlocked(resp, secretBlobs, workflowRecords)
	}
	c.mu.Lock()
	// Propagate structured wake or transport errors.
	if invokeErr != nil {
		return nil, invokeErr
	}
	return resp, nil
}

// decodeFunctionInvokeRequest parses an optional bounded JSON body for POST /v1/functions/{name}/invoke.
func decodeFunctionInvokeRequest(r *http.Request) (model.FunctionInvokeRequest, error) {
	var input model.FunctionInvokeRequest
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxFunctionInvokeBodyBytes+1))
	// Reject unreadable or oversized invoke request envelopes.
	if err != nil || len(raw) > maxFunctionInvokeBodyBytes {
		return input, model.Err("INVALID_REQUEST", "Function invoke request exceeds 1 MiB")
	}
	// Allow an empty body to invoke with default POST and empty payload.
	if len(strings.TrimSpace(string(raw))) > 0 {
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.DisallowUnknownFields()
		// Enforce strict field names on invoke requests.
		if err := dec.Decode(&input); err != nil {
			return input, model.Err("INVALID_REQUEST", "Invalid function invoke payload")
		}
	}
	return validateFunctionInvokeRequest(input)
}

// validateFunctionInvokeRequest normalizes and validates invoke method, path, headers and body.
func validateFunctionInvokeRequest(input model.FunctionInvokeRequest) (model.FunctionInvokeRequest, error) {
	method := strings.ToUpper(strings.TrimSpace(input.Method))
	// Default omitted HTTP method to POST.
	if method == "" {
		method = http.MethodPost
	}
	// Restrict invoked methods to standard HTTP verbs.
	switch method {
	// Accept common REST and webhook methods.
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead:
		input.Method = method
	// Reject arbitrary or non-standard HTTP verbs.
	default:
		return input, model.Err("INVALID_REQUEST", "Invalid function invoke method")
	}
	// Reject control characters or query/fragment injection in sub-paths.
	if strings.ContainsAny(input.Path, " \t\r\n\\#") || strings.Contains(input.Path, "..") {
		return input, model.Err("INVALID_REQUEST", "Invalid function invoke path")
	}
	// Validate caller-supplied header count and syntax.
	if err := validateFunctionInvokeHeaders(input.Headers); err != nil {
		return input, err
	}
	return input, nil
}

// validateFunctionInvokeHeaders bounds custom headers passed through function invoke.
func validateFunctionInvokeHeaders(headers map[string]string) error {
	// Cap total header entries to prevent amplification.
	if len(headers) > 32 {
		return model.Err("INVALID_REQUEST", "At most 32 headers may be supplied")
	}
	// Check every header name and value against RFC-safe characters.
	for k, v := range headers {
		// Reject CRLF injection or oversized header values.
		if len(k) == 0 || len(k) > 128 || !functionHeaderNameRE.MatchString(k) || len(v) > 4096 || strings.ContainsAny(v, "\r\n") {
			return model.Err("INVALID_REQUEST", "Invalid function invoke header")
		}
	}
	return nil
}

// functionInvokeTimeout bounds direct invocation latency using the function's configured timeoutSeconds.
func functionInvokeTimeout(spec model.Project) time.Duration {
	// Honor the function's validated timeoutSeconds when present.
	if spec.TimeoutSeconds > 0 {
		return time.Duration(spec.TimeoutSeconds) * time.Second
	}
	return time.Duration(model.DefaultFunctionTimeoutSeconds) * time.Second
}

// snapshotRedactionSources copies encrypted secret revisions and workflow result ciphertexts under c.mu.
func (c *Controller) snapshotRedactionSources() ([]string, []string) {
	blobs := make([]string, 0, len(c.state.Secrets))
	// Copy every retained secret ciphertext so rollback revisions remain protected during redaction.
	for _, secret := range c.state.Secrets {
		// Retain each stored revision ciphertext for out-of-lock decryption.
		for _, encrypted := range secret.Revisions {
			blobs = append(blobs, encrypted)
		}
	}
	results := make([]string, 0, len(c.state.WorkflowRecords))
	// Copy encrypted workflow result strings by value so concurrent mutations cannot race reads.
	for _, record := range c.state.WorkflowRecords {
		if record != nil && record.Result != "" {
			results = append(results, record.Result)
		}
	}
	return blobs, results
}

// redactFunctionResponseUnlocked decrypts each secret once outside c.mu and scrubs body and headers.
func (c *Controller) redactFunctionResponseUnlocked(resp model.FunctionInvokeResponse, blobs []string, workflowResults []string) model.FunctionInvokeResponse {
	resp.Headers = maps.Clone(resp.Headers)
	replacer := c.buildFunctionRedactor(blobs)
	// Scrub direct secret matches from body and headers in one pass when secrets exist.
	if replacer != nil {
		resp.Body = replacer.Replace(resp.Body)
		// Apply the shared replacer to every response header value.
		for k, v := range resp.Headers {
			resp.Headers[k] = replacer.Replace(v)
		}
	}
	return c.redactFunctionWorkflowOutputs(resp, workflowResults)
}

// buildFunctionRedactor decrypts each secret ciphertext once into a reusable strings.Replacer.
func (c *Controller) buildFunctionRedactor(blobs []string) *strings.Replacer {
	pairs := make([]string, 0, len(blobs)*2)
	// Decrypt each retained secret revision once per invocation rather than once per header.
	for _, encrypted := range blobs {
		plain, err := c.store.Decrypt(encrypted)
		// Include only successfully decrypted non-empty secrets in the replacer.
		if err == nil && plain != "" {
			pairs = append(pairs, plain, "[REDACTED]")
		}
	}
	// Skip replacer allocation when no secrets are configured.
	if len(pairs) == 0 {
		return nil
	}
	return strings.NewReplacer(pairs...)
}

// redactFunctionWorkflowOutputs scrubs private workflow step outputs from function responses outside c.mu.
func (c *Controller) redactFunctionWorkflowOutputs(resp model.FunctionInvokeResponse, workflowResults []string) model.FunctionInvokeResponse {
	// Decrypt each retained workflow record once and scrub all output values across body and headers.
	for _, encrypted := range workflowResults {
		result, err := c.workflowResult(&WorkflowRecord{Result: encrypted})
		// Skip unreadable workflow records without altering response fields.
		if err != nil {
			continue
		}
		// Scrub each workflow step output and any embedded URL credentials.
		for _, private := range result.StepOutputs() {
			resp.Body = redactConnection(resp.Body, private)
			// Apply the same output scrubber to every response header.
			for k, v := range resp.Headers {
				resp.Headers[k] = redactConnection(v, private)
			}
		}
	}
	return resp
}

// ResolveFunctionAuthSecret decrypts the pinned gateway auth secret for idleGateway after restarts.
func (c *Controller) ResolveFunctionAuthSecret(name string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	app := c.state.Applications[name]
	// Missing or deleted functions have no active gateway secret.
	if app == nil || app.Status == "deleted" {
		return "", model.Err("NOT_FOUND", "Function not found")
	}
	ref, ok := app.SecretRefs[model.FunctionAuthSecretKey]
	// Functions without pinned auth secret refs cannot satisfy authenticated modes.
	if !ok {
		return "", model.Err("SECRET_NOT_FOUND", "Function auth secret reference not found")
	}
	secret := c.state.Secrets[ref.Name]
	// Reject missing secret records cleanly.
	if secret == nil {
		return "", model.Err("SECRET_NOT_FOUND", "Function auth secret unavailable")
	}
	return c.store.Decrypt(secret.Revisions[ref.Revision])
}

// functionPlanChanges builds the non-secret function summary included in deployment plans.
func functionPlanChanges(spec model.Project) map[string]any {
	authMode := "public"
	// Surface the gateway auth mode in plan review without exposing secret values.
	if spec.Auth != nil && spec.Auth.Mode != "" {
		authMode = spec.Auth.Mode
	}
	out := map[string]any{
		"kind":           model.FunctionKind,
		"idleTimeout":    spec.IdleTimeout,
		"timeoutSeconds": spec.TimeoutSeconds,
		"authMode":       authMode,
	}
	// Include optional cron trigger details in the plan summary.
	if spec.Schedule != "" {
		out["schedule"] = spec.Schedule
		out["timeZone"] = spec.TimeZone
	}
	return out
}

// functionCronSpec lowers a function's top-level schedule into a controller-managed HTTP cron job.
func functionCronSpec(spec model.Project) model.Project {
	// Leave non-function workloads and unscheduled functions unchanged.
	if !model.IsFunction(spec) || spec.Schedule == "" || len(spec.Cron) != 0 || spec.Route == "" {
		return spec
	}
	routeURL := spec.Route
	// Ensure the scheduled HTTP target includes the canonical https:// scheme.
	if !strings.Contains(routeURL, "://") {
		routeURL = "https://" + routeURL
	}
	headers := map[string]string{}
	// Attach the pinned bearer credential placeholder when the function uses bearer gateway auth.
	if spec.Auth != nil && spec.Auth.Mode == "bearer" {
		headers["Authorization"] = "Bearer ${" + functionCronSecretEnvKey + "}"
	}
	timeout := spec.TimeoutSeconds
	// Default scheduled invocation timeout to 30 seconds.
	if timeout <= 0 {
		timeout = model.DefaultFunctionTimeoutSeconds
	}
	out := spec
	out.Cron = map[string]model.CronSchedule{
		"schedule": {
			Schedule: spec.Schedule,
			TimeZone: spec.TimeZone,
			HTTP: &model.CronHTTP{
				Method:         http.MethodPost,
				URL:            routeURL,
				Headers:        headers,
				TimeoutSeconds: timeout,
			},
		},
	}
	return out
}

// functionCronSecretRefs maps the pinned auth/function secret to a placeholder-compatible key for HTTP crons.
func functionCronSecretRefs(spec model.Project, refs map[string]SecretRef) map[string]SecretRef {
	// Only scheduled bearer functions need an env-compatible alias for the auth secret ref.
	if !model.IsFunction(spec) || spec.Schedule == "" || spec.Auth == nil || spec.Auth.Mode != "bearer" {
		return refs
	}
	ref, ok := refs[model.FunctionAuthSecretKey]
	// Preserve original refs when no auth secret was pinned.
	if !ok {
		return refs
	}
	copied := maps.Clone(refs)
	copied[functionCronSecretEnvKey] = ref
	return copied
}

// allowFunctionActionRoute authorizes scoped action tokens for GET /v1/functions and POST /v1/functions/{name}/invoke.
func (c *Controller) allowFunctionActionRoute(r *http.Request, g *Authorization, p []string) bool {
	// Read-only listing requires apps.read permission.
	if r.Method == http.MethodGet && len(p) == 2 && p[1] == "functions" {
		return containsName(g.Actions, model.AppsRead)
	}
	// Invoking a function requires apps.deploy or apps.start on the targeted app or swarm and remaining grant uses.
	if r.Method == http.MethodPost && len(p) == 4 && p[1] == "functions" && p[3] == "invoke" {
		allowed := containsName(g.Actions, model.AppsDeploy) || containsName(g.Actions, model.AppsStart)
		return allowed && g.hasRemainingUse() && grantSwarmApp(g, c.appSwarmID(p[2]), p[2])
	}
	return false
}
