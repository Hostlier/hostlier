package controller

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"hostlier/internal/model"
)

// handle serializes API state changes and persists successful requests before responding.
func (c *Controller) handle(w http.ResponseWriter, r *http.Request, local bool) {
	// Tunnel traffic never enters the management API or holds its lock while streaming.
	if c.servePublicSurface(w, r, local) {
		return
	}
	c.handleManagement(w, r, local)
}

// handleManagement is shared by the HTTP SDK and the CLI command RPC.
func (c *Controller) handleManagement(w http.ResponseWriter, r *http.Request, local bool) {
	// Independent reads perform their own authentication without retaining the aggregate lock.
	if c.serveUnserializedRead(w, r, local) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	// Extend the response deadline for bounded backup, export, and pull work.
	if strings.HasSuffix(r.URL.Path, "/backups") || strings.HasSuffix(r.URL.Path, "/export") || strings.HasSuffix(r.URL.Path, "/execute") || (r.Method == http.MethodPost && (r.URL.Path == "/v1/tunnels" || strings.HasSuffix(r.URL.Path, "/artifacts/pull") || strings.HasSuffix(r.URL.Path, "/packages/pull"))) {
		http.NewResponseController(w).SetWriteDeadline(time.Now().Add(c.opts.LongOperationTimeout))
	}
	r.Body = http.MaxBytesReader(w, r.Body, apiBodyLimit(r, local))
	payload, err := c.dispatchResponse(r, local)
	// Translate failures into safe public error responses.
	if err != nil {
		public := &model.Error{Code: "REQUEST_FAILED", Message: "Request failed"}
		var e *model.Error
		// Preserve recognized typed errors while hiding arbitrary internal diagnostics.
		if errors.As(err, &e) {
			public = e
		}
		status := errorStatus(public.Code)
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]any{"error": public})
		return
	}
	w.Write(append(payload, '\n'))
}

// apiBodyLimit keeps the larger HTTP allowance on local administration and
// remote routes with larger bounded payloads.
func apiBodyLimit(r *http.Request, local bool) int64 {
	if local || largeManagementBody(r) {
		return maxRequestBytes
	}
	return 1 << 20
}

// largeManagementBody covers encoded artifact/package chunks and deployment specifications.
func largeManagementBody(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	if artifactChunkRoute(r) || packageChunkRoute(r) {
		return true
	}
	path := r.URL.Path
	if _, inner, ok := model.FleetPath(path); ok {
		path = inner
	}
	return path == "/v1/plans" || path == "/v1/planning" || path == "/v1/provisioning"
}

// dispatchResponse freezes mutable references before releasing the lock for response writes.
func (c *Controller) dispatchResponse(r *http.Request, local bool) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out, err := c.dispatch(r, local)
	// Read-only requests, stateless function invokes, and pending poll responses never write the aggregate or incur SQLite synchronization.
	if err == nil && r.Method != http.MethodGet && r.Method != http.MethodHead && !nonMutatingPost(r) && !nonMutatingPollResult(r, out) {
		err = c.store.Save(c.state)
		c.signalJobChange()
		c.observations.notify()
	}
	// Errors carry no state references and are serialized after releasing the lock.
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

// nonMutatingPost identifies stateless data-plane POST endpoints that do not alter controller state.
func nonMutatingPost(r *http.Request) bool {
	// Only POST requests can enter the stateless invoke fast path.
	if r.Method != http.MethodPost {
		return false
	}
	if r.URL.Path == "/v1/fleet-joins/poll" {
		return true
	}
	p := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	return len(p) == 4 && p[0] == "v1" && p[1] == "functions" && p[3] == "invoke"
}

// nonMutatingPollResult reports whether a public polling endpoint returned a non-mutating status
// (such as "pending") that must not append audit events or trigger full SQLite persistence.
func nonMutatingPollResult(r *http.Request, out any) bool {
	if r.Method != http.MethodPost {
		return false
	}
	if r.URL.Path != "/v1/pairing/poll" && r.URL.Path != "/v1/access/pair/poll" {
		return false
	}
	switch v := out.(type) {
	case map[string]string:
		return v["status"] == "pending"
	case map[string]any:
		s, _ := v["status"].(string)
		return s != "" && s != "complete"
	}
	return false
}

// endpointNotFound returns a consistent typed error for unsupported API routes.
func endpointNotFound() (any, error) { return nil, model.Err("NOT_FOUND", "Endpoint not found") }

// publicEndpoint identifies the minimal health and enrollment routes that need no bearer credential.
func publicEndpoint(r *http.Request, p []string) bool {
	// These endpoints verify hardware-key authority rather than trusting a bearer credential.
	if publicFleetJoin(r) || publicHumanEndpoint(r) || publicEmailEndpoint(r) || publicAccessEndpoint(r) {
		return true
	}
	// Allow unauthenticated health probes without exposing controller state.
	if r.Method == "GET" && r.URL.Path == "/health" {
		return true
	}
	// Keep every route except the exact enrollment entry points authenticated.
	if r.Method != "POST" || len(p) != 3 || p[0] != "v1" || p[1] != "pairing" {
		return false
	}
	return map[string]bool{"redeem": true, "requests": true, "poll": true}[p[2]]
}

// authenticate separates trusted local administration from remote bearer authentication.
func (c *Controller) authenticate(r *http.Request, local, public bool) (string, error) {
	actor := ""
	// Trust the protected local listener as the administrator identity.
	if local {
		actor = "local"
		// Only the pinned mTLS host listener can attach delegated actor authority.
		if authority, ok := r.Context().Value(fleetContext{}).(hostAuthority); ok {
			actor = authority.Actor
		}
		// Remote nonpublic routes must authenticate a live bearer credential.
	} else if !public {
		auth := ""
		// Accept credentials only from the explicit bearer authorization scheme.
		if header := r.Header.Get("Authorization"); strings.HasPrefix(header, "Bearer ") {
			auth = strings.TrimPrefix(header, "Bearer ")
		}
		if strings.HasPrefix(auth, "hl_oauth_") {
			return c.authenticateOAuthBearer(r, auth)
		}
		// Check enrolled client records while preserving credential privacy.
		want := []byte(verifier(auth))
		for _, client := range c.state.Clients {
			// Match only live client credential verifiers in constant time.
			if !client.Revoked && subtle.ConstantTimeCompare([]byte(client.Verifier), want) == 1 {
				if err := c.verifyClientAccess(r, client); err != nil {
					return "", err
				}
				actor = client.ID
			}
		}
		// Reject this path: Authentication required.
		if actor == "" {
			return "", model.Err("UNAUTHORIZED", "Authentication required")
		}
	}

	return actor, nil
}

// enrollmentRate limits issuance and polling separately by source host, ignoring source ports.
func (c *Controller) enrollmentRate(r *http.Request, p []string) error {

	// When traffic arrives via the local Caddy/Nginx reverse proxy on loopback, use the
	// rightmost non-loopback IP from X-Forwarded-For so external clients do not share one bucket.
	rateKey := clientSourceIP(r)
	limit := 60
	// Keep polling in its own larger budget so it cannot exhaust issuance quota.
	if len(p) == 3 && p[2] == "poll" {
		rateKey += "|poll"
		limit = 1200
	}
	entry := c.rates[rateKey]
	now := c.opts.Now()
	// Start a fresh request window after the previous minute expires.
	if now.Sub(entry.start) > 60000000000 {
		entry = rate{start: now}
	}
	entry.count++
	c.rates[rateKey] = entry
	// Reject this path: Enrollment rate limit exceeded.
	if entry.count > limit {
		return model.Err("RATE_LIMITED", "Enrollment rate limit exceeded")
	}
	// Bound in-memory rate state by evicting an entry when capacity is reached.
	if len(c.rates) > 10000 {
		// Evict one rate record to keep memory usage bounded.
		for key := range c.rates {
			delete(c.rates, key)
			break
		}
	}

	return nil
}

// dispatch authenticates and rate-limits requests before selecting their resource handler.
func (c *Controller) dispatch(r *http.Request, local bool) (any, error) {
	p := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	public := publicEndpoint(r, p)
	actor, err := c.authenticate(r, local, public)
	// Authenticate protected routes before exposing any state or selecting a handler.
	if err != nil {
		return nil, err
	}
	// Return a minimal response for public health probes.
	if r.URL.Path == "/health" && r.Method == "GET" {
		return map[string]any{"ok": true}, nil
	}
	// Reject routes outside the versioned API namespace.
	if len(p) < 2 || p[0] != "v1" {
		return endpointNotFound()
	}
	if err := c.authorizeDispatch(r, p, public, local); err != nil {
		return nil, err
	}
	// Host generation is checked under the same lock as the protected mutation.
	if err := c.checkHostAuthority(r); err != nil {
		return nil, err
	}
	// Root-owned local administration is an explicit audited recovery boundary, never bearer authority.
	if actor == "local" && model.RequiresHumanApproval(r.Method, r.URL.Path) {
		c.log("Privileged local administration: "+r.Method+" "+r.URL.Path, "", "warn")
	}
	if r.URL.Path == "/v1/fleet/master" && local && actor == "local" {
		return c.localMaster(r)
	}
	if r.URL.Path == "/v1/controller/backup" && r.Method == "POST" && local && actor == "local" {
		return c.localControllerBackup(r)
	}
	return c.routeAPI(r, p, actor)
}

// routeAPI is reachable only after authentication/preparation checks or durable human approval consumption.
func (c *Controller) routeAPI(r *http.Request, p []string, actor string) (any, error) {
	result, err := c.routeAPIAction(r, p, actor)
	// Audit mutating management requests without appending state events for stateless invokes or pending polls.
	if err == nil && r.Method != "GET" && r.Method != "HEAD" && !nonMutatingPost(r) && !nonMutatingPollResult(r, result) {
		c.log("Request completed: "+r.Method+" "+r.URL.Path, "", "info")
		entry := &c.state.Events[len(c.state.Events)-1]
		entry.Actor = actor
		// Tag application-scoped audit events with the target application name.
		if len(p) > 2 && p[1] == "apps" {
			entry.Application = p[2]
		}
	}
	return result, err
}

// routeAPIAction admits maintenance reservations before selecting the protected operation.
func (c *Controller) routeAPIAction(r *http.Request, p []string, actor string) (any, error) {
	if err := c.checkControlPlaneRoute(p[1]); err != nil {
		return nil, err
	}
	if c.opts.Runtime.Name() == "memory" && !memoryAPISurface(p[1]) {
		return nil, model.Err("CONTROLLER_MODE", "This capability is unavailable on a memory controller")
	}
	if p[1] == "memory" {
		return c.apiMemory(r, p, actor)
	}
	if p[1] == "fleet-joins" {
		return c.apiFleetJoin(r, p, actor == "local", actor)
	}
	// Accepted workload mutations cannot race the detached controller installer.
	if err := c.checkMaintenanceMutation(r); err != nil {
		return nil, err
	}
	if p[1] == "swarms" {
		return c.apiSwarms(r, p, actor)
	}
	// Controller maintenance retains the same authenticated and approved dispatcher.
	if p[1] == "controller" {
		return c.apiControllerMaintenance(r, p, actor)
	}
	if p[1] == "authorizations" {
		return c.apiAuthorizations(r, p, actor)
	}
	if p[1] == "email" {
		return c.apiEmail(r, p, actor)
	}
	if r.Method == "GET" && len(p) == 2 && p[1] == "host-state" {
		return map[string]any{"generation": c.state.Generation, "hostname": c.state.Hostname}, nil
	}
	if p[1] == "hosts" {
		return c.apiHosts(r, p, actor)
	}
	handlers := map[string]func(*http.Request, []string, string) (any, error){"functions": c.apiFunctions, "workflow-runs": c.apiWorkflowRuns, "tunnels": c.apiTunnels, "relays": c.apiRelays, "fused": c.apiFused, "access": c.apiAccess, "app-access": c.apiAppAccess, "packages": c.apiPackages, "package-uploads": c.apiPackageUploads, "backup-ticks": c.apiRecovery, "recovery-review": c.apiRecovery, "backup-destinations": c.apiRecovery, "backup-policies": c.apiRecovery, "recovery-jobs": c.apiRecovery, "upgrades": c.apiRecovery, "backup-imports": c.apiRecovery, "human": c.apiHuman, "approvals": c.apiApprovals, "planning": c.apiPlanning, "provisioning": c.apiProvisioning, "workflows": c.apiWorkflows, "artifacts": c.apiArtifacts, "pairing": c.apiPairing, "clients": c.apiClients, "secrets": c.apiSecrets, "backups": c.apiBackups, "resource-plans": c.apiResourcePlans, "resources": c.apiResources, "plans": c.apiPlans, "apps": c.apiApps, "status": c.apiStatus, "operations": c.apiOperations, "doctor": c.apiDoctor, "logs": c.apiLogs, "domains": c.apiDomains}
	// Dispatch only recognized API resource names.
	if handler := handlers[p[1]]; handler != nil {
		return handler(r, p, actor)
	}
	return endpointNotFound()
}

// emptyBody rejects unexpected payload fields on bodyless actions.
func emptyBody(r *http.Request) error {
	raw, err := io.ReadAll(r.Body)
	// Reject unreadable payloads before declaring an action body empty.
	if err != nil {
		return err
	}
	trimmed := strings.TrimSpace(string(raw))
	// Accept empty payloads as well as empty-object or null JSON from approval wrappers.
	if trimmed == "" || trimmed == "{}" || trimmed == "null" {
		return nil
	}
	return model.Err("INVALID_REQUEST", "Unexpected request fields")
}

// busy protects applications that already have queued or running work.
func (c *Controller) busy(name string) bool {
	if c.volumeRestores[name] {
		return true
	}
	// Inspect accepted operations as well as active state before allowing conflicting work.
	for _, o := range c.state.Operations {
		// Report only queued or running operations for the selected application.
		if o.Name == name && (o.Status == "queued" || o.Status == "running") {
			return true
		}
	}
	return false
}

// actionRequest bounds the recognized JSON fields for this API action.
type actionRequest struct {
	Action string `json:"action"`
	Purge  bool   `json:"purge"`
}

// validAction restricts lifecycle actions and permits purge only with deletion.
func validAction(b actionRequest) bool {
	allowed := map[string]bool{"stop": true, "start": true, "restart": true, "delete": true}
	return allowed[b.Action] && (!b.Purge || b.Action == "delete")
}

// acceptOperation persists accepted work before handing it to the background executor.
func (c *Controller) acceptOperation(op *Operation) (any, error) {
	priorVersion := c.state.Version
	if op.Kind == "deploy" && op.Spec.Kind == model.CronKind {
		c.state.Version = max(c.state.Version, 4)
	}
	if op.Kind == "deploy" && len(op.Spec.Cron) != 0 {
		c.state.Version = max(c.state.Version, 5)
	}
	var job *ProvisioningJob
	if op.JobID != "" {
		job = c.state.ProvisioningJobs[op.JobID]
		if job == nil || job.Actor != op.Actor || job.Name != op.Name || job.OperationID != "" {
			return nil, model.Err("IDEMPOTENCY_CONFLICT", "Provisioning operation already accepted or mismatched")
		}
		job.OperationID = op.ID
	}
	c.state.Operations[op.ID] = op
	c.state.Generation++
	// Require durable state persistence before reporting success or scheduling side effects.
	if err := c.saveOperationWorkflow(op, "accepted"); err != nil {
		delete(c.state.Operations, op.ID)
		if job != nil {
			job.OperationID = ""
		}
		c.state.Generation--
		c.state.Version = priorVersion
		return nil, err
	}
	c.enqueue(op.ID)
	return map[string]string{"operationId": op.ID, "workflowRunId": op.WorkflowRunID}, nil
}

// errorStatus maps public error categories to stable HTTP response codes.
func errorStatus(code string) int {
	status := 400
	// Map safe public errors to stable HTTP semantics.
	switch code {
	// Exporters and sleeping functions report transient runtime unavailability with 503.
	case "TELEMETRY_UNAVAILABLE", "HOST_UNAVAILABLE", "FUNCTION_UNAVAILABLE":
		status = 503
	// Require authentication for unavailable bearer identities.
	case "UNAUTHORIZED":
		status = 401
	// Distinguish invalid enrollment and missing consent from ordinary request errors.
	case "INVALID_ENROLLMENT", "APPROVAL_REQUIRED", "HUMAN_APPROVAL_REQUIRED", "HUMAN_NOT_ENROLLED", "HUMAN_ORIGIN", "HUMAN_VERIFICATION", "APPROVAL_INVALID":
		status = 403
	// Hide unavailable or actor-inaccessible identities behind a not-found response.
	case "NOT_FOUND", "SWARM_NOT_FOUND":
		status = 404
	// Report state conflicts so callers review current state before retrying.
	case "SWARM_EXISTS", "SWARM_NOT_EMPTY", "SWARM_BUSY", "SWARM_MEMBERSHIP", "STALE_PLAN", "ROUTE_CONFLICT", "APP_BUSY", "SECRET_IN_USE", "IDEMPOTENCY_CONFLICT", "PLAN_CONSUMED", "DOMAIN_IN_USE", "RESOURCE_BUSY", "RESOURCE_IN_USE", "RESOURCE_CONFLICT", "CONFIG_CHANGED":
		status = 409
	// Tell callers to back off when enrollment capacity is exhausted.
	case "RATE_LIMITED", "ENROLLMENT_LIMIT":
		status = 429
	}

	return status
}

// matches checks the full route shape before a handler accesses path segments.
func matches(r *http.Request, p []string, method string, length int, tail string) bool {
	// Reject a method or path-length mismatch before inspecting its tail.
	if r.Method != method || len(p) != length {
		return false
	}
	return tail == "" || p[length-1] == tail
}

// authorizeDispatch rate-limits public ceremonies and prevents direct remote mutation.
func (c *Controller) authorizeDispatch(r *http.Request, p []string, public, local bool) error {
	// Apply issuance or polling limits before processing public enrollment traffic.
	if public && r.URL.Path != "/v1/email/session" {
		// Bound unauthenticated enrollment traffic before allocating or consuming challenge state.
		if err := c.enrollmentRate(r, p); err != nil {
			return err
		}
	}
	// Every protected mutation requires a server-retained, hardware-key-verified request.
	if !local && model.RequiresHumanApproval(r.Method, r.URL.Path) {
		return model.Err("HUMAN_APPROVAL_REQUIRED", "Submit this request through /v1/approvals for owner approval or a scoped deployment grant")
	}
	return nil
}

// servePublicSurface isolates relay and tunnel hostnames first, then serves memory, app access, and public ceremonies.
func (c *Controller) servePublicSurface(w http.ResponseWriter, r *http.Request, local bool) bool {
	return c.serveRelay(w, r, local) || c.serveTunnel(w, r, local) || c.serveMemory(w, r) || c.serveAppAccess(w, r) || c.serveFusedCallback(w, r) || c.serveOAuthPublic(w, r) || c.serveAccessPage(w, r) || c.serveCollectorRegistry(w, r)
}

// clientSourceIP extracts the client IP for rate limiting, joining all X-Forwarded-For headers when behind a loopback proxy.
func clientSourceIP(r *http.Request) string {
	rateKey, _, splitErr := net.SplitHostPort(r.RemoteAddr)
	if splitErr != nil {
		rateKey = r.RemoteAddr
	}
	if ip := net.ParseIP(rateKey); ip != nil && ip.IsLoopback() {
		if xff := strings.Join(r.Header.Values("X-Forwarded-For"), ","); xff != "" {
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				candidate := strings.TrimSpace(parts[i])
				if parsed := net.ParseIP(candidate); parsed != nil && !parsed.IsLoopback() {
					return parsed.String()
				}
			}
		}
	}
	return rateKey
}

// verifyClientAccess binds a signed request to both its device identity and deployment scope.
func (c *Controller) verifyClientAccess(r *http.Request, client *Client) error {
	// Scope checks cannot precede proof of possession of the registered device key.
	if err := c.verifyDeviceRequest(r, client); err != nil {
		return err
	}
	return c.checkScopedRoute(r, client)
}
