package runtime

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"hostlier/internal/config"
	"hostlier/internal/model"
)

const (
	// maxIdleHMACBodyBytes bounds request bodies buffered for HMAC-SHA256 verification.
	maxIdleHMACBodyBytes int64 = 10 << 20
	// maxFunctionInvokeResponseBytes bounds response bodies returned by InvokeFunction.
	maxFunctionInvokeResponseBytes int64 = 2 << 20
)

// SetIdleAuthResolver registers an encrypted secret lookup used by idleGateway after restarts.
func SetIdleAuthResolver(adapter model.Runtime, resolver func(string) (string, error)) {
	// Attach the resolver to the underlying base runtime for both Docker and K3s adapters.
	switch a := adapter.(type) {
	// Docker owns the base Runtime directly.
	case *Runtime:
		a.setIdleAuthResolver(resolver)
	// K3s delegates idle gateway state to its base Runtime.
	case *K3s:
		a.base.setIdleAuthResolver(resolver)
	}
}

// setIdleAuthResolver stores the secret resolver on Runtime and any active idleGateway.
func (r *Runtime) setIdleAuthResolver(resolver func(string) (string, error)) {
	r.idleAuthMu.Lock()
	r.idleAuthResolver = resolver
	r.idleAuthMu.Unlock()
}

// setIdleAuthSecret caches or clears an in-memory gateway auth secret without touching state.json.
func (r *Runtime) setIdleAuthSecret(name, secret string) {
	r.idleAuthMu.Lock()
	defer r.idleAuthMu.Unlock()
	// Allocate the in-memory secret cache lazily on first authenticated function.
	if r.idleAuth == nil {
		r.idleAuth = map[string]string{}
	}
	// Clear stale credentials when a function switches to public mode or has no secret.
	if secret == "" {
		delete(r.idleAuth, name)
		return
	}
	r.idleAuth[name] = secret
}

// idleAuthSecret returns the cached or controller-resolved auth secret for an application.
func (r *Runtime) idleAuthSecret(name string) string {
	r.idleAuthMu.Lock()
	secret := r.idleAuth[name]
	resolver := r.idleAuthResolver
	r.idleAuthMu.Unlock()
	// Return the cached in-memory secret when already populated by Deploy or a prior lookup.
	if secret != "" || resolver == nil {
		return secret
	}
	resolved, err := resolver(name)
	// Fail closed when the encrypted secret store cannot supply the pinned revision.
	if err != nil || resolved == "" {
		return ""
	}
	r.setIdleAuthSecret(name, resolved)
	return resolved
}

// matchIdlePath reports whether reqPath matches routePath on an exact path segment boundary.
func matchIdlePath(reqPath, routePath string) bool {
	_, ok := config.MatchRoutePrefix(reqPath, routePath)
	return ok
}

// stripRoutePrefix removes a matched non-root route prefix from an outgoing proxy URL.
func stripRoutePrefix(u *url.URL, prefix string) {
	// Root routes have no prefix to strip.
	if prefix == "" || prefix == "/" {
		return
	}
	trimmed, ok := config.MatchRoutePrefix(u.Path, prefix)
	// Only strip when the path matches on a segment boundary.
	if !ok {
		return
	}
	u.Path = trimmed
	u.RawPath = ""
}

// verifyIdleAuth enforces gateway auth before waking a sleeping function container.
func verifyIdleAuth(w http.ResponseWriter, req *http.Request, auth model.FunctionAuth, secret string) bool {
	// Dispatch by normalized gateway auth mode and fail closed on unknown modes.
	switch auth.Mode {
	// Public mode admits requests without inspecting credentials.
	case "", "public":
		return true
	// Bearer mode compares Authorization: Bearer <token> in constant time.
	case "bearer":
		return verifyBearerAuth(w, req, secret)
	// HMAC mode verifies the SHA-256 signature of the raw request body.
	case "hmac":
		return verifyHMACAuth(w, req, auth.Header, secret)
	// Reject any unrecognized authentication mode without waking capacity.
	default:
		http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
		return false
	}
}

// verifyBearerAuth validates an Authorization Bearer token without waking a sleeping container.
func verifyBearerAuth(w http.ResponseWriter, req *http.Request, secret string) bool {
	// Fail closed when the auth secret cannot be loaded from memory or the encrypted store.
	if secret == "" {
		http.Error(w, "Function authentication unavailable", http.StatusServiceUnavailable)
		return false
	}
	// Compare credentials in constant time via the shared gateway auth helper.
	if !config.VerifyBearerHeader(req.Header.Get("Authorization"), secret) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
		return false
	}
	return true
}

// verifyHMACAuth validates a bounded body's HMAC-SHA256 signature and restores req.Body for proxying.
func verifyHMACAuth(w http.ResponseWriter, req *http.Request, headerName, secret string) bool {
	// Fail closed when the signing secret cannot be resolved.
	if secret == "" {
		http.Error(w, "Function authentication unavailable", http.StatusServiceUnavailable)
		return false
	}
	// Fall back to Hostlier's standard signature header when omitted.
	if headerName == "" {
		headerName = model.DefaultFunctionHMACHeader
	}
	rawHeader := req.Header.Get(headerName)
	// Reject missing or malformed signature headers before reading the body.
	if _, ok := config.DecodeHMACSignature(rawHeader); !ok {
		http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
		return false
	}
	body, status := readBoundedHMACBody(req)
	// Reject unreadable or oversized request bodies without waking capacity.
	if status != 0 {
		http.Error(w, http.StatusText(status), status)
		return false
	}
	// Compare computed and supplied digests in constant time via the shared gateway helper.
	if !config.VerifyHMACHeader(rawHeader, secret, body) {
		http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
		return false
	}
	return true
}

// readBoundedHMACBody reads up to maxIdleHMACBodyBytes and rewinds req.Body for upstream delivery.
func readBoundedHMACBody(req *http.Request) ([]byte, int) {
	// Treat a nil body as an empty byte slice.
	if req.Body == nil {
		return nil, 0
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, maxIdleHMACBodyBytes+1))
	_ = req.Body.Close()
	// Report read interruptions as bad requests.
	if err != nil {
		return nil, http.StatusBadRequest
	}
	// Reject payloads exceeding the gateway HMAC buffering cap.
	if int64(len(body)) > maxIdleHMACBodyBytes {
		return nil, http.StatusRequestEntityTooLarge
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	return body, 0
}

// InvokeFunction wakes a sleeping Docker function if needed and executes one bounded HTTP request.
func (r *Runtime) InvokeFunction(ctx context.Context, name string, input model.FunctionInvokeRequest) (model.FunctionInvokeResponse, error) {
	return r.invokeFunction(ctx, name, input)
}

// InvokeFunction wakes a sleeping K3s function if needed and executes one bounded HTTP request.
func (k *K3s) InvokeFunction(ctx context.Context, name string, input model.FunctionInvokeRequest) (model.FunctionInvokeResponse, error) {
	return k.base.invokeFunction(ctx, name, input)
}

// invokeFunction resolves the active upstream (waking through idleGateway when asleep) and proxies one call.
func (r *Runtime) invokeFunction(ctx context.Context, name string, input model.FunctionInvokeRequest) (model.FunctionInvokeResponse, error) {
	upstream, routePath, strip, release, err := r.prepareFunctionUpstream(ctx, name)
	// Abort when the function is missing, stopped or failed to wake.
	if err != nil {
		return model.FunctionInvokeResponse{}, err
	}
	defer release()
	targetPath := resolveInvokePath(routePath, input.Path, strip)
	return sendFunctionHTTPRequest(ctx, upstream, targetPath, input)
}

// prepareFunctionUpstream admits an idle route (waking if sleeping) or falls back to direct state lookup.
func (r *Runtime) prepareFunctionUpstream(ctx context.Context, name string) (string, string, bool, func(), error) {
	// Prefer the live idle gateway so sleeping functions wake cleanly and stay warm during invocation.
	if r.idle != nil {
		upstream, routePath, strip, release, ok, err := r.idle.admitByName(ctx, name)
		// Return the gateway result when the function is registered there.
		if ok || err != nil {
			return upstream, routePath, strip, release, err
		}
	}
	return r.directFunctionUpstream(name)
}

// directFunctionUpstream looks up a running non-idle function's private upstream address.
func (r *Runtime) directFunctionUpstream(name string) (string, string, bool, func(), error) {
	noop := noopRelease
	r.mu.Lock()
	s, err := r.read()
	r.mu.Unlock()
	// Propagate state read errors without guessing an upstream.
	if err != nil {
		return "", "", false, noop, err
	}
	app, ok := s.Apps[name]
	// Reject missing, stopped or non-ready deployments.
	if !ok || app.Status != "running" || app.Upstream == "" {
		return "", "", false, noop, model.Err("NOT_FOUND", "Running function upstream not found")
	}
	routePath := "/"
	// Resolve the function's route path when configured.
	if route, parseErr := config.ParseRoute(app.Spec.Route, nil, ""); parseErr == nil {
		routePath = route.Path
	}
	strip := app.Spec.Proxy != nil && app.Spec.Proxy.StripPrefix
	return app.Upstream, routePath, strip, noop, nil
}

// noopRelease is a no-op callback used when no idleGateway slot was acquired.
func noopRelease() {}

// resolveInvokePath builds the container request path from the route prefix, caller sub-path and stripPrefix.
func resolveInvokePath(routePath, subPath string, strip bool) string {
	cleaned := strings.TrimSpace(subPath)
	// Normalize explicit sub-paths to begin with a leading slash.
	if cleaned != "" && !strings.HasPrefix(cleaned, "/") {
		cleaned = "/" + cleaned
	}
	// StripPrefix deployments expect container-relative paths directly.
	if strip || routePath == "" || routePath == "/" {
		// Default omitted sub-paths to root.
		if cleaned == "" {
			return "/"
		}
		return cleaned
	}
	// Combine non-root route prefix with any optional sub-path.
	if cleaned == "" || cleaned == "/" {
		return routePath
	}
	return routePath + cleaned
}

// sendFunctionHTTPRequest executes a single private HTTP request against the woken function backend.
func sendFunctionHTTPRequest(ctx context.Context, upstream, targetPath string, input model.FunctionInvokeRequest) (model.FunctionInvokeResponse, error) {
	req, err := buildFunctionHTTPRequest(ctx, upstream, targetPath, input)
	// Reject malformed paths or methods before contacting the backend.
	if err != nil {
		return model.FunctionInvokeResponse{}, err
	}
	start := time.Now()
	// Functions run in untrusted containers; never follow redirects from the controller's host network namespace.
	client := &http.Client{
		Transport:     idleTransport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	// Translate transport failures into a structured runtime error.
	if err != nil {
		return model.FunctionInvokeResponse{}, model.Err("FUNCTION_UNAVAILABLE", "Function request failed")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxFunctionInvokeResponseBytes+1))
	// Reject interrupted or oversized function responses.
	if err != nil || int64(len(data)) > maxFunctionInvokeResponseBytes {
		return model.FunctionInvokeResponse{}, model.Err("RUNTIME_RESPONSE", "Function response exceeded its limit")
	}
	return model.FunctionInvokeResponse{
		Status:     resp.StatusCode,
		Headers:    flattenResponseHeaders(resp.Header),
		Body:       string(data),
		DurationMs: time.Since(start).Milliseconds(),
	}, nil
}

// buildFunctionHTTPRequest constructs an outbound loopback request for InvokeFunction.
func buildFunctionHTTPRequest(ctx context.Context, upstream, targetPath string, input model.FunctionInvokeRequest) (*http.Request, error) {
	method := strings.ToUpper(strings.TrimSpace(input.Method))
	// Default function invocations to POST.
	if method == "" {
		method = http.MethodPost
	}
	var bodyReader io.Reader
	// Attach a body reader only when payload bytes were supplied.
	if input.Body != "" {
		bodyReader = strings.NewReader(input.Body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+upstream+targetPath, bodyReader)
	// Normalize URL and method construction errors.
	if err != nil {
		return nil, model.Err("INVALID_REQUEST", "Invalid function invocation request")
	}
	// Default Content-Type to application/json for non-empty bodies unless overridden.
	if input.Body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	// Copy explicitly supplied caller headers.
	for k, v := range input.Headers {
		req.Header.Set(k, v)
	}
	return req, nil
}

// flattenResponseHeaders extracts the first value of each non-empty HTTP header.
func flattenResponseHeaders(h http.Header) map[string]string {
	headers := map[string]string{}
	// Copy the first value of each response header for compact JSON output.
	for k, vals := range h {
		// Include only populated header fields.
		if len(vals) > 0 {
			headers[k] = vals[0]
		}
	}
	return headers
}
