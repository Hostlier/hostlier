package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"hostlier/internal/config"
	"hostlier/internal/model"
	"hostlier/internal/workflowrun"
)

const workflowAPIMaxBodyBytes = 64 * 1024

// workflowAPIRoute holds one deployed kind: workflow's live HTTP API binding.
type workflowAPIRoute struct {
	name       string
	host       string
	basePath   string
	url        string
	spec       model.Project
	secretRefs map[string]SecretRef
}

// workflowAPIGateway serves user-exposed HTTP APIs for deployed kind: workflow apps on loopback.
type workflowAPIGateway struct {
	controller *Controller
	mu         sync.RWMutex
	routes     []*workflowAPIRoute
	server     *http.Server
	listener   net.Listener
	addr       string
}

// workflowAPIOwner scopes exposed-API runs strictly to the workflow deployment that owns them.
func workflowAPIOwner(appName string) string { return "workflow-api:" + appName }

// initWorkflowAPIGateway restores exposed workflow API routes from persisted controller state.
func (c *Controller) initWorkflowAPIGateway() error {
	c.workflowAPI = &workflowAPIGateway{controller: c, addr: c.opts.WorkflowAPIAddr}
	// Default to Hostlier's reserved loopback address when no test override was provided.
	if c.workflowAPI.addr == "" {
		c.workflowAPI.addr = model.WorkflowAPIAddress
	}
	return c.syncWorkflowAPIGateway()
}

// closeWorkflowAPIGateway stops the loopback workflow HTTP API listener during controller shutdown.
func (c *Controller) closeWorkflowAPIGateway() {
	// Skip shutdown when the workflow API gateway was never initialized.
	if c.workflowAPI == nil {
		return
	}
	c.workflowAPI.close()
}

// syncWorkflowAPIGateway rebuilds live API routes from all active kind: workflow applications.
func (c *Controller) syncWorkflowAPIGateway() error {
	// Skip route publishing when the gateway has not been initialized yet.
	if c.workflowAPI == nil {
		return nil
	}
	c.mu.Lock()
	routes := collectWorkflowAPIRoutes(c.state.Applications)
	c.mu.Unlock()
	return c.workflowAPI.publish(routes)
}

// syncWorkflowAPIGatewayLocked rebuilds live API routes while the caller already holds c.mu.
func (c *Controller) syncWorkflowAPIGatewayLocked() error {
	// Skip route publishing when the gateway has not been initialized yet.
	if c.workflowAPI == nil {
		return nil
	}
	routes := collectWorkflowAPIRoutes(c.state.Applications)
	return c.workflowAPI.publish(routes)
}

// collectWorkflowAPIRoutes builds sorted longest-prefix route entries for all running workflow APIs.
func collectWorkflowAPIRoutes(apps map[string]*Application) []*workflowAPIRoute {
	routes := []*workflowAPIRoute{}
	// Include only active kind: workflow deployments that explicitly expose an HTTP API.
	for _, app := range apps {
		// Skip stopped apps and deployments without an exposed workflow HTTP API.
		if app == nil || app.Status != "running" || !model.HasWorkflowAPI(app.Spec) {
			continue
		}
		parsed, err := config.ParseRoute(app.Spec.API.Route, nil, "")
		// Ignore malformed persisted routes instead of blocking other workflow routes.
		if err != nil {
			continue
		}
		basePath := parsed.Path
		// Treat root routes as an empty prefix for clean sub-path slicing.
		if basePath == "/" {
			basePath = ""
		}
		routes = append(routes, &workflowAPIRoute{
			name: app.Name, host: strings.ToLower(parsed.Hostname), basePath: basePath,
			url: parsed.URL, spec: app.Spec, secretRefs: app.SecretRefs,
		})
	}
	// Sort longest path prefix first so nested workflow routes match before shorter prefixes.
	sort.Slice(routes, func(i, j int) bool {
		// Prefer deeper path mounts before shorter prefixes on the same host.
		if len(routes[i].basePath) != len(routes[j].basePath) {
			return len(routes[i].basePath) > len(routes[j].basePath)
		}
		return routes[i].name < routes[j].name
	})
	return routes
}

// publish replaces the gateway route table and opens the loopback listener lazily when needed.
func (g *workflowAPIGateway) publish(routes []*workflowAPIRoute) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	// Bind the loopback listener only when at least one workflow exposes an API.
	if g.server == nil && len(routes) > 0 && g.controller.opts.Runtime.Name() != "memory" {
		listener, err := net.Listen("tcp", g.addr)
		// Fail deployment when the loopback gateway port cannot be bound.
		if err != nil {
			return err
		}
		g.listener = listener
		g.addr = listener.Addr().String()
		g.server = &http.Server{Handler: g, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: time.Minute}
		go g.server.Serve(listener)
	}
	g.routes = routes
	return nil
}

// close shuts down the gateway HTTP server if it was started.
func (g *workflowAPIGateway) close() {
	g.mu.Lock()
	srv := g.server
	g.server, g.listener = nil, nil
	g.mu.Unlock()
	// Close the active HTTP server outside the mutex.
	if srv != nil {
		_ = srv.Close()
	}
}

// match finds the longest-prefix workflow API route for the request host and path.
func (g *workflowAPIGateway) match(r *http.Request) (*workflowAPIRoute, string) {
	host := r.Host
	// Strip any explicit port from the Host header before matching canonical hostnames.
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(host)
	reqPath := r.URL.Path
	g.mu.RLock()
	defer g.mu.RUnlock()
	// Routes are ordered longest-prefix-first for deterministic segment matching.
	for _, route := range g.routes {
		// Restrict prefix matching to routes bound to the requested hostname.
		if route.host != host {
			continue
		}
		// Match on a clean path segment boundary using the shared gateway helper.
		if sub, ok := config.MatchRoutePrefix(reqPath, route.basePath); ok {
			return route, sub
		}
	}
	return nil, ""
}

// ServeHTTP handles external workflow API requests: start, status, signal, and cancel.
func (g *workflowAPIGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	route, subPath := g.match(r)
	// Return 404 when no active workflow API owns this host and path.
	if route == nil {
		writeWorkflowAPIError(w, http.StatusNotFound, "NOT_FOUND", "Workflow API route not found")
		return
	}
	// App access runs before api.auth so both must pass when both are configured.
	if model.InviteOnly(route.spec) && !g.controller.workflowAccessAllowed(r, route) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeWorkflowAPIError(w, http.StatusUnauthorized, "ACCESS_REQUIRED", "A valid Hostlier access token is required")
		return
	}
	// Read bounded body once so HMAC and Ed25519 device signature verification and JSON parsing share the exact raw bytes.
	body, err := readBoundedBody(r, workflowAPIMaxBodyBytes)
	// Reject oversized request bodies before verifying signatures or allocating JSON buffers.
	if err != nil {
		writeWorkflowAPIError(w, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "Request body exceeds 64 KiB")
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	// Verify workflow API authentication before touching durable workflow state.
	if status, code, msg := g.authorize(r, route, body); status != 0 {
		writeWorkflowAPIError(w, status, code, msg)
		return
	}
	g.dispatch(w, r, route, subPath, body)
}

// readBoundedBody reads at most limit bytes from r.Body without trusting Content-Length.
func readBoundedBody(r *http.Request, limit int64) ([]byte, error) {
	// Treat requests without a body (such as GET or empty POST) as empty byte slices.
	if r.Body == nil {
		return nil, nil
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	// Propagate underlying stream read failures to the caller.
	if err != nil {
		return nil, err
	}
	// Enforce the hard byte cap regardless of declared Content-Length.
	if int64(len(data)) > limit {
		return nil, errors.New("body too large")
	}
	return data, nil
}

// authorize enforces the deployed workflow's api.auth policy before any run mutation or read.
func (g *workflowAPIGateway) authorize(r *http.Request, route *workflowAPIRoute, body []byte) (int, string, string) {
	auth := route.spec.API.Auth
	// Default to standard Hostlier controller authentication when mode is omitted or controller.
	if auth == nil || auth.Mode == "controller" {
		return g.authorizeControllerGrant(r, route)
	}
	// Public routes explicitly opt out of gateway authentication.
	if auth.Mode == "public" {
		return 0, "", ""
	}
	secret, err := g.resolveRouteSecret(route)
	// Fail closed with 503 if the pinned auth secret cannot be decrypted.
	if err != nil || secret == "" {
		return http.StatusServiceUnavailable, "AUTH_UNAVAILABLE", "Workflow API secret unavailable"
	}
	// Bearer mode verifies the Authorization header against the pinned Hostlier secret.
	if auth.Mode == "bearer" {
		// Reject missing or mismatched bearer tokens in constant time.
		if !config.VerifyBearerHeader(r.Header.Get("Authorization"), secret) {
			return http.StatusUnauthorized, "UNAUTHORIZED", "Valid bearer token required"
		}
		return 0, "", ""
	}
	// HMAC mode verifies the configured signature header over the raw request body.
	if !config.VerifyHMACHeader(r.Header.Get(auth.Header), secret, body) {
		return http.StatusUnauthorized, "UNAUTHORIZED", "Valid HMAC-SHA256 signature required"
	}
	return 0, "", ""
}

// authorizeControllerGrant validates standard Hostlier credentials with admin or scoped workflows.run permission under c.mu.
func (g *workflowAPIGateway) authorizeControllerGrant(r *http.Request, route *workflowAPIRoute) (int, string, string) {
	g.controller.mu.Lock()
	defer g.controller.mu.Unlock()
	actor, err := g.controller.authenticateWorkflowAPICallerLocked(r)
	// Reject unauthenticated requests before inspecting controller grants.
	if err != nil {
		return http.StatusUnauthorized, "UNAUTHORIZED", "Valid Hostlier controller credentials required"
	}
	if g.controller.maintenanceAdministrator(actor) == nil {
		return 0, "", ""
	}
	requireUse := r.Method != http.MethodGet
	if !g.controller.hasWorkflowRunGrantForApp(actor, route.name, requireUse) {
		return http.StatusForbidden, "FORBIDDEN", "Credential lacks workflows.run permission"
	}
	return 0, "", ""
}

// resolveRouteSecret decrypts the workflow deployment's pinned API auth secret revision.
func (g *workflowAPIGateway) resolveRouteSecret(route *workflowAPIRoute) (string, error) {
	g.controller.mu.Lock()
	defer g.controller.mu.Unlock()
	secrets, err := g.controller.operationSecrets(route.secretRefs)
	// Propagate decryption or missing-revision errors so auth fails closed.
	if err != nil {
		return "", err
	}
	return secrets["WORKFLOW_API_SECRET"], nil
}

// dispatch routes the relative workflow API path to start, status, signal, or cancel handlers.
func (g *workflowAPIGateway) dispatch(w http.ResponseWriter, r *http.Request, route *workflowAPIRoute, subPath string, body []byte) {
	segments := splitPathSegments(subPath)
	// Support both /runs/... and shorthand /... paths cleanly.
	if len(segments) > 0 && segments[0] == "runs" {
		segments = segments[1:]
	}
	// GET /{runId} returns durable run status and output.
	if r.Method == http.MethodGet && len(segments) == 1 {
		g.handleStatus(w, route, segments[0])
		return
	}
	// POST requests handle run start, external signal delivery, and cancellation.
	if r.Method == http.MethodPost {
		g.dispatchPost(w, r, route, segments, body)
		return
	}
	writeWorkflowAPIError(w, http.StatusNotFound, "NOT_FOUND", "Workflow API endpoint not found")
}

// dispatchPost routes POST subpaths to start, signal, or cancel actions.
func (g *workflowAPIGateway) dispatchPost(w http.ResponseWriter, r *http.Request, route *workflowAPIRoute, segments []string, body []byte) {
	// Dispatch according to relative path shape.
	switch {
	// POST / starts a new durable workflow run.
	case len(segments) == 0:
		g.handleStart(w, r, route, body)
	// POST /{runId}/signal/{name} delivers an external signal payload.
	case len(segments) == 3 && segments[1] == "signal":
		g.handleSignal(w, route, segments[0], segments[2], body)
	// POST /{runId}/cancel cancels an active or waiting run.
	case len(segments) == 2 && segments[1] == "cancel":
		g.handleCancel(w, route, segments[0])
	// Reject unknown POST subpaths with 404.
	default:
		writeWorkflowAPIError(w, http.StatusNotFound, "NOT_FOUND", "Workflow API endpoint not found")
	}
}

// splitPathSegments extracts nonempty slash-separated segments from a cleaned relative path.
func splitPathSegments(p string) []string {
	trimmed := strings.Trim(p, "/")
	// Return nil for root paths so callers can check len(segments) == 0.
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "/")
}

// handleStart starts a durable workflow run and optionally waits up to api.syncWaitSeconds.
func (g *workflowAPIGateway) handleStart(w http.ResponseWriter, r *http.Request, route *workflowAPIRoute, body []byte) {
	// Return 503 when the controller does not have a durable workflow engine configured.
	if g.controller.workflowRuns == nil {
		writeWorkflowAPIError(w, http.StatusServiceUnavailable, "UNSUPPORTED_RUNTIME", "Durable workflows require K3s runtime")
		return
	}
	input, err := normalizeWorkflowJSONPayload(body)
	// Reject malformed or oversized JSON input before creating a durable run.
	if err != nil {
		writeWorkflowAPIError(w, http.StatusBadRequest, "INVALID_INPUT", "Input must be valid JSON smaller than 64 KiB")
		return
	}
	wf := model.WorkflowAppTarget(route.spec)
	reqID := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	// Generate a fresh request ID when the caller did not supply an Idempotency-Key header.
	if reqID == "" {
		reqID = "api-" + random()[:16]
	}
	start := workflowrun.Start{RequestID: reqID, Package: wf.Package, Digest: wf.Digest, Input: input, Timeout: wf.TimeoutSeconds}
	// Apply deployment-level CPU and memory resource caps to started workflow pods.
	if route.spec.Resources != nil {
		start.CPU, start.Memory = route.spec.Resources.CPU, route.spec.Resources.Memory
	}
	run, err := g.controller.workflowRuns.Start(r.Context(), workflowAPIOwner(route.name), start)
	// Map idempotency conflicts to 409 and other admission rejections to 400.
	if err != nil {
		status := http.StatusBadRequest
		// Preserve 409 Conflict when an Idempotency-Key is reused with different input.
		if errors.Is(err, workflowrun.ErrConflict) {
			status = http.StatusConflict
		}
		writeWorkflowAPIError(w, status, "START_FAILED", err.Error())
		return
	}
	g.respondAfterStart(w, r, route, run)
}

// respondAfterStart returns 202 immediately or blocks up to the bounded ?wait= duration.
func (g *workflowAPIGateway) respondAfterStart(w http.ResponseWriter, r *http.Request, route *workflowAPIRoute, run workflowrun.Run) {
	waitDur := parseSyncWait(r.URL.Query().Get("wait"), route.spec.API.SyncWaitSeconds)
	// Optionally wait up to the bounded sync duration before falling back to 202 Accepted.
	if waitDur > 0 {
		waitCtx, cancel := context.WithTimeout(r.Context(), waitDur)
		defer cancel()
		finished, err := g.controller.workflowRuns.WaitForCompletion(waitCtx, run.ID)
		// Return synchronous 200/422/500 immediately if the run reached a terminal status in time.
		if err == nil {
			writeTerminalWorkflowAPIResponse(w, finished)
			return
		}
		// Refresh the latest persisted run snapshot before returning 202 Accepted.
		if latest, getErr := g.controller.store.GetWorkflowRun(run.ID); getErr == nil {
			run = latest
		}
	}
	resp := map[string]any{
		"runId":     run.ID,
		"status":    run.Status,
		"statusUrl": route.url + "/runs/" + run.ID,
	}
	// Expose the awaited signal name when the run has already paused on WaitForSignal.
	if run.WaitingSignal != "" {
		resp["waitingSignal"] = run.WaitingSignal
	}
	// Expose the next wake timestamp when sleeping or waiting with a timeout.
	if run.WakeAt > 0 {
		resp["wakeAt"] = run.WakeAt
	}
	writeWorkflowAPIJSON(w, http.StatusAccepted, resp)
}

// writeTerminalWorkflowAPIResponse maps a completed or failed run to a synchronous HTTP status.
func writeTerminalWorkflowAPIResponse(w http.ResponseWriter, run workflowrun.Run) {
	// Return 200 OK with the workflow's JSON output on success.
	if run.Status == "succeeded" {
		writeWorkflowAPIJSON(w, http.StatusOK, map[string]any{
			"runId":  run.ID,
			"status": run.Status,
			"output": json.RawMessage(run.Result),
		})
		return
	}
	status := http.StatusUnprocessableEntity
	// Report blocked runs as 500 because operator intervention is required.
	if run.Status == "blocked" {
		status = http.StatusInternalServerError
	}
	writeWorkflowAPIJSON(w, status, map[string]any{
		"runId":  run.ID,
		"status": run.Status,
		"code":   run.Code,
	})
}

// parseSyncWait parses ?wait=<seconds|duration> capped to the deployment's approved syncWaitSeconds.
func parseSyncWait(raw string, maxSeconds int) time.Duration {
	// Disable synchronous waiting when disallowed by spec or omitted by caller.
	if maxSeconds <= 0 || strings.TrimSpace(raw) == "" {
		return 0
	}
	trimmed := strings.TrimSpace(raw)
	// Allow ?wait=true as shorthand for the full configured syncWaitSeconds cap.
	if trimmed == "true" {
		return time.Duration(maxSeconds) * time.Second
	}
	// Support plain integer second counts such as ?wait=15.
	if secs, err := strconv.Atoi(trimmed); err == nil && secs > 0 {
		// Clamp caller-requested seconds to the deployment's syncWaitSeconds ceiling.
		if secs > maxSeconds {
			secs = maxSeconds
		}
		return time.Duration(secs) * time.Second
	}
	// Support Go duration literals such as ?wait=10s or ?wait=500ms.
	if d, err := time.ParseDuration(trimmed); err == nil && d > 0 {
		capDur := time.Duration(maxSeconds) * time.Second
		// Clamp caller-requested durations to the deployment's syncWaitSeconds ceiling.
		if d > capDur {
			return capDur
		}
		return d
	}
	return 0
}

// handleStatus returns status and output for one run owned by this workflow deployment.
func (g *workflowAPIGateway) handleStatus(w http.ResponseWriter, route *workflowAPIRoute, runID string) {
	run, ok := g.loadOwnedRun(w, route, runID)
	// Stop when the run does not exist or belongs to another workflow deployment.
	if !ok {
		return
	}
	resp := map[string]any{
		"runId":     run.ID,
		"status":    run.Status,
		"createdAt": run.CreatedAt,
		"updatedAt": run.UpdatedAt,
	}
	// Include failure or interruption code when present on the run.
	if run.Code != "" {
		resp["code"] = run.Code
	}
	// Include the awaited external signal name while paused on WaitForSignal.
	if run.WaitingSignal != "" {
		resp["waitingSignal"] = run.WaitingSignal
	}
	// Include the scheduled wake timestamp while sleeping or waiting with a deadline.
	if run.WakeAt > 0 {
		resp["wakeAt"] = run.WakeAt
	}
	// Include the persisted JSON result once the run has succeeded.
	if run.Status == "succeeded" && len(run.Result) > 0 {
		resp["output"] = json.RawMessage(run.Result)
	}
	writeWorkflowAPIJSON(w, http.StatusOK, resp)
}

// handleSignal delivers a durable external signal to a run owned by this workflow deployment.
func (g *workflowAPIGateway) handleSignal(w http.ResponseWriter, route *workflowAPIRoute, runID, signalName string, body []byte) {
	// Reject signal delivery unless api.allowSignals was explicitly approved in the spec.
	if !route.spec.API.AllowSignals {
		writeWorkflowAPIError(w, http.StatusForbidden, "SIGNALS_DISABLED", "External signals are not enabled on this workflow API")
		return
	}
	// Enforce strict per-workflow run ownership before buffering or delivering a signal.
	if _, ok := g.loadOwnedRun(w, route, runID); !ok {
		return
	}
	payload, err := normalizeWorkflowJSONPayload(body)
	// Reject invalid or oversized signal payloads before mutating run state.
	if err != nil {
		writeWorkflowAPIError(w, http.StatusBadRequest, "INVALID_INPUT", "Signal payload must be valid JSON smaller than 64 KiB")
		return
	}
	run, err := g.controller.workflowRuns.Signal(runID, signalName, payload)
	// Surface signal validation, terminal-run, or buffer-limit rejections as 400.
	if err != nil {
		writeWorkflowAPIError(w, http.StatusBadRequest, "SIGNAL_FAILED", err.Error())
		return
	}
	writeWorkflowAPIJSON(w, http.StatusAccepted, map[string]any{
		"runId":  run.ID,
		"signal": signalName,
		"status": run.Status,
	})
}

// handleCancel cancels an active or waiting run owned by this workflow deployment.
func (g *workflowAPIGateway) handleCancel(w http.ResponseWriter, route *workflowAPIRoute, runID string) {
	// Reject cancellation unless api.allowCancel was explicitly approved in the spec.
	if !route.spec.API.AllowCancel {
		writeWorkflowAPIError(w, http.StatusForbidden, "CANCEL_DISABLED", "Run cancellation is not enabled on this workflow API")
		return
	}
	// Enforce strict per-workflow run ownership before cancelling the run.
	if _, ok := g.loadOwnedRun(w, route, runID); !ok {
		return
	}
	run, err := g.controller.workflowRuns.Change(runID, "cancel")
	// Return 400 if the run cannot be cancelled in its current state.
	if err != nil {
		writeWorkflowAPIError(w, http.StatusBadRequest, "CANCEL_FAILED", err.Error())
		return
	}
	writeWorkflowAPIJSON(w, http.StatusAccepted, map[string]any{
		"runId":  run.ID,
		"status": run.Status,
	})
}

// loadOwnedRun fetches runID and enforces strict cross-workflow tenant isolation.
func (g *workflowAPIGateway) loadOwnedRun(w http.ResponseWriter, route *workflowAPIRoute, runID string) (workflowrun.Run, bool) {
	run, err := g.controller.store.GetWorkflowRun(runID)
	// Return 404 for both missing runs and runs owned by another workflow to prevent enumeration.
	if err != nil || run.Owner != workflowAPIOwner(route.name) {
		writeWorkflowAPIError(w, http.StatusNotFound, "NOT_FOUND", "Workflow run not found")
		return workflowrun.Run{}, false
	}
	return run, true
}

// normalizeWorkflowJSONPayload defaults empty bodies to {} and rejects invalid or oversized JSON.
func normalizeWorkflowJSONPayload(body []byte) (json.RawMessage, error) {
	trimmed := strings.TrimSpace(string(body))
	// Default empty request bodies to an empty JSON object.
	if trimmed == "" {
		return json.RawMessage(`{}`), nil
	}
	raw := json.RawMessage(trimmed)
	// Enforce bounded JSON validity before handing payloads to the workflow journal.
	if len(raw) >= workflowAPIMaxBodyBytes || !json.Valid(raw) {
		return nil, errors.New("invalid JSON payload")
	}
	return raw, nil
}

// writeWorkflowAPIJSON writes a JSON response with no-store caching and nosniff protection.
func writeWorkflowAPIJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// writeWorkflowAPIError writes a consistent redacted error envelope.
func writeWorkflowAPIError(w http.ResponseWriter, status int, code, message string) {
	writeWorkflowAPIJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

// workflowAccessAllowed fails closed when app access is not initialized.
func (c *Controller) workflowAccessAllowed(r *http.Request, route *workflowAPIRoute) bool {
	base := route.basePath
	if base == "" {
		base = "/"
	}
	return c.appAccess != nil && c.appAccess.AllowedRequest(r, route.name, route.host, base)
}
