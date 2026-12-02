// Package functionkit provides a zero-dependency HTTP runtime wrapper for Hostlier functions.
package functionkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

const (
	// DefaultMaxBodyBytes limits incoming request payloads to 1 MiB unless overridden.
	DefaultMaxBodyBytes int64 = 1 << 20
	// DefaultPort is the default container HTTP port expected by Hostlier functions.
	DefaultPort = "8080"
	// DefaultShutdownGrace bounds in-flight request draining on SIGTERM or SIGINT.
	DefaultShutdownGrace = 15 * time.Second
)

// Config controls runtime defaults for Serve, ServeContext and NewHandler.
type Config struct {
	MaxBodyBytes  int64
	BasePath      string
	Port          string
	ShutdownGrace time.Duration
	Addr          string
}

// Option customizes a Config before starting or wrapping a function handler.
type Option func(*Config)

// WithMaxBodyBytes sets the maximum allowed request body size in bytes.
func WithMaxBodyBytes(limit int64) Option {
	// Return an option closure that overrides the configured body size limit.
	return func(c *Config) {
		c.MaxBodyBytes = limit
	}
}

// WithBasePath sets the mounted route prefix whose <basePath>/healthz probe is served automatically.
func WithBasePath(basePath string) Option {
	// Return an option closure that overrides the mounted route prefix.
	return func(c *Config) {
		c.BasePath = basePath
	}
}

// WithPort sets the TCP port listened to by Serve and ServeContext.
func WithPort(port string) Option {
	// Return an option closure that overrides the default TCP port.
	return func(c *Config) {
		c.Port = port
	}
}

// WithAddr overrides the full listen address (for example "127.0.0.1:0" in tests).
func WithAddr(addr string) Option {
	// Return an option closure that overrides the listener bind address.
	return func(c *Config) {
		c.Addr = addr
	}
}

// WithShutdownGrace sets the graceful shutdown timeout when SIGTERM or SIGINT arrives.
func WithShutdownGrace(grace time.Duration) Option {
	// Return an option closure that overrides the graceful shutdown window.
	return func(c *Config) {
		c.ShutdownGrace = grace
	}
}

// HTTPError lets typed JSON handlers return an explicit HTTP status code and client-safe message.
type HTTPError struct {
	Status  int
	Message string
}

// Error implements the error interface using the client-safe message.
func (e *HTTPError) Error() string {
	// Fall back to the HTTP status text when no explicit message was provided.
	if e.Message == "" {
		return http.StatusText(e.Status)
	}
	return e.Message
}

// Errorf creates an HTTPError with an explicit status code and formatted client-safe message.
func Errorf(status int, format string, args ...any) error {
	return &HTTPError{Status: status, Message: fmt.Sprintf(format, args...)}
}

// defaultConfig builds a Config from environment variables and explicit options.
func defaultConfig(opts []Option) Config {
	cfg := Config{
		MaxBodyBytes:  DefaultMaxBodyBytes,
		BasePath:      envBasePath(),
		Port:          envPort(),
		ShutdownGrace: DefaultShutdownGrace,
	}
	// Apply explicit caller overrides in order.
	for _, opt := range opts {
		// Ignore nil options defensively.
		if opt != nil {
			opt(&cfg)
		}
	}
	// Restore the default body limit when an option sets a non-positive value.
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = DefaultMaxBodyBytes
	}
	// Restore the default grace period when an option sets a non-positive duration.
	if cfg.ShutdownGrace <= 0 {
		cfg.ShutdownGrace = DefaultShutdownGrace
	}
	cfg.BasePath = normalizeBasePath(cfg.BasePath)
	return cfg
}

// envBasePath reads the mounted path prefix from standard Hostlier/Minion environment variables.
func envBasePath() string {
	// Prefer the function-specific base path when explicitly configured.
	if value := strings.TrimSpace(os.Getenv("FUNCTION_BASE_PATH")); value != "" {
		return value
	}
	return strings.TrimSpace(os.Getenv("MINION_BASE_PATH"))
}

// envPort resolves the listening port from PORT or falls back to DefaultPort.
func envPort() string {
	// Honor the container PORT contract when supplied by the runtime.
	if port := strings.TrimSpace(os.Getenv("PORT")); port != "" {
		return port
	}
	return DefaultPort
}

// normalizeBasePath canonicalizes a route prefix to either "" or "/segment/...".
func normalizeBasePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	// Empty or root paths require no prefixed health endpoint.
	if trimmed == "" || trimmed == "/" {
		return ""
	}
	// Ensure a single leading slash and no trailing slash.
	if !strings.HasPrefix(trimmed, "/") {
		trimmed = "/" + trimmed
	}
	return strings.TrimRight(trimmed, "/")
}

// NewHandler wraps a user handler with /healthz readiness and bounded request bodies.
func NewHandler(handler http.Handler, opts ...Option) http.Handler {
	cfg := defaultConfig(opts)
	prefixedHealth := ""
	// Serve <basePath>/healthz alongside /healthz when mounted under a prefix.
	if cfg.BasePath != "" {
		prefixedHealth = cfg.BasePath + "/healthz"
	}
	// Wrap the user handler with readiness interception and request size bounds.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Answer readiness probes before touching user code or request bodies.
		if isHealthRequest(r, prefixedHealth) {
			writeHealthResponse(w, r.Method)
			return
		}
		// Reject requests cleanly when no user handler was supplied.
		if handler == nil {
			http.NotFound(w, r)
			return
		}
		// Enforce a bounded request body for every incoming invocation.
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, cfg.MaxBodyBytes)
		}
		handler.ServeHTTP(w, r)
	})
}

// isHealthRequest reports whether the request targets a built-in readiness endpoint.
func isHealthRequest(r *http.Request, prefixedHealth string) bool {
	// Only GET and HEAD probes trigger automatic readiness responses.
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	return r.URL.Path == "/healthz" || (prefixedHealth != "" && r.URL.Path == prefixedHealth)
}

// writeHealthResponse writes a compact JSON readiness payload.
func writeHealthResponse(w http.ResponseWriter, method string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	// HEAD responses omit the response body per HTTP semantics.
	if method != http.MethodHead {
		_, _ = w.Write([]byte(`{"ok":true}` + "\n"))
	}
}

// Serve runs handler on PORT (default 8080) with automatic /healthz and graceful SIGTERM/SIGINT shutdown.
func Serve(handler http.Handler, opts ...Option) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	return ServeContext(ctx, handler, opts...)
}

// ServeContext runs handler until ctx is cancelled, then drains active requests gracefully.
func ServeContext(ctx context.Context, handler http.Handler, opts ...Option) error {
	cfg := defaultConfig(opts)
	addr := cfg.Addr
	// Listen on all interfaces at the selected port unless an explicit address was given.
	if addr == "" {
		addr = ":" + cfg.Port
	}
	listener, err := net.Listen("tcp", addr)
	// Fail immediately when the configured port cannot be bound.
	if err != nil {
		return err
	}
	return serveListener(ctx, listener, NewHandler(handler, opts...), cfg.ShutdownGrace)
}

// serveListener owns the HTTP server lifecycle and graceful shutdown on a bound listener.
func serveListener(ctx context.Context, listener net.Listener, handler http.Handler, grace time.Duration) error {
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	errCh := make(chan error, 1)
	// Serve requests in a dedicated goroutine so shutdown signals can interrupt cleanly.
	go func() {
		errCh <- server.Serve(listener)
	}()
	// Wait for either an unexpected listener failure or a shutdown signal.
	select {
	// Return serve failures directly unless the server closed cleanly.
	case err := <-errCh:
		// ErrServerClosed is expected during coordinated shutdown.
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	// Begin graceful draining when the process context is cancelled.
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), grace)
		defer cancel()
		shutdownErr := server.Shutdown(shutdownCtx)
		serveErr := <-errCh
		// Preserve shutdown errors while ignoring the expected ErrServerClosed.
		if shutdownErr != nil {
			return shutdownErr
		}
		// Ignore the expected ErrServerClosed emitted after Shutdown completes.
		if errors.Is(serveErr, http.ErrServerClosed) {
			return nil
		}
		return serveErr
	}
}

// JSON adapts a typed Go function into an http.Handler with bounded JSON decoding and safe errors.
func JSON[In, Out any](fn func(context.Context, In) (Out, error)) http.Handler {
	// Return an HTTP handler that decodes In, invokes fn and encodes Out.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Reject HTTP methods that cannot invoke a JSON function endpoint.
		if !allowedJSONMethod(r.Method) {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var input In
		// Decode non-empty request bodies while enforcing body size limits.
		if status, msg := decodeJSONBody(r, &input); status != 0 {
			writeJSONError(w, status, msg)
			return
		}
		output, err := fn(r.Context(), input)
		// Map handler errors to explicit HTTPError statuses or a redacted 500 response.
		if err != nil {
			writeHandlerError(w, err)
			return
		}
		writeJSONResponse(w, http.StatusOK, output)
	})
}

// allowedJSONMethod permits JSON invocations and empty-body GET triggers.
func allowedJSONMethod(method string) bool {
	// Standard REST and webhook methods can invoke JSON functions.
	switch method {
	// Admit body-carrying HTTP methods plus GET for zero-arg triggers.
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodGet:
		return true
	// Reject unsupported verbs such as DELETE or OPTIONS.
	default:
		return false
	}
}

// decodeJSONBody reads a bounded JSON payload, treating empty bodies as the zero value of target.
func decodeJSONBody(r *http.Request, target any) (int, string) {
	// Missing bodies leave the zero value intact for parameterless functions.
	if r.Body == nil {
		return 0, ""
	}
	raw, err := io.ReadAll(r.Body)
	// Report body limit violations with HTTP 413 rather than a generic 400.
	if err != nil {
		var maxErr *http.MaxBytesError
		// Preserve payload-too-large semantics for bounded function requests.
		if errors.As(err, &maxErr) {
			return http.StatusRequestEntityTooLarge, "request body too large"
		}
		return http.StatusBadRequest, "failed to read request body"
	}
	// Allow empty bodies for cron or zero-argument invocations.
	if len(strings.TrimSpace(string(raw))) == 0 {
		return 0, ""
	}
	// Reject malformed JSON syntax before invoking user logic.
	if err := json.Unmarshal(raw, target); err != nil {
		return http.StatusBadRequest, "invalid JSON request body"
	}
	return 0, ""
}

// writeHandlerError writes an explicit HTTPError or a redacted 500 JSON error.
func writeHandlerError(w http.ResponseWriter, err error) {
	var httpErr *HTTPError
	// Expose only explicitly constructed HTTPError messages to external callers.
	if errors.As(err, &httpErr) && httpErr.Status >= 400 && httpErr.Status <= 599 {
		writeJSONError(w, httpErr.Status, httpErr.Error())
		return
	}
	writeJSONError(w, http.StatusInternalServerError, "internal error")
}

// writeJSONError serializes a standard JSON error envelope.
func writeJSONError(w http.ResponseWriter, status int, message string) {
	writeJSONResponse(w, status, map[string]string{"error": message})
}

// writeJSONResponse encodes payload as JSON with the given HTTP status code.
func writeJSONResponse(w http.ResponseWriter, status int, payload any) {
	data, err := json.Marshal(payload)
	// Fall back to a static 500 if the user output cannot be marshaled.
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"failed to encode response"}` + "\n"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(data, '\n'))
}
