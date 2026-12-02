package functionkit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// greetRequest is the typed input used by JSON handler tests.
type greetRequest struct {
	Name string `json:"name"`
}

// greetResponse is the typed output used by JSON handler tests.
type greetResponse struct {
	Greeting string `json:"greeting"`
}

// newTestGreetHandler builds a bounded JSON test handler with explicit error branches.
func newTestGreetHandler() http.Handler {
	// Adapt the typed greeting function with a small 64-byte payload cap.
	return NewHandler(JSON(func(_ context.Context, in greetRequest) (greetResponse, error) {
		// Return explicit client errors via HTTPError.
		if in.Name == "bad" {
			return greetResponse{}, Errorf(http.StatusUnprocessableEntity, "invalid name")
		}
		// Return unexpected internal errors that must be redacted.
		if in.Name == "boom" {
			return greetResponse{}, errors.New("db password leaked")
		}
		// Default empty input for cron/zero-arg calls.
		if in.Name == "" {
			return greetResponse{Greeting: "hello world"}, nil
		}
		return greetResponse{Greeting: "hello " + in.Name}, nil
	}), WithMaxBodyBytes(64))
}

// TestHealthEndpoints verifies /healthz and basePath-prefixed /healthz responses.
func TestHealthEndpoints(t *testing.T) {
	t.Setenv("FUNCTION_BASE_PATH", "/fn/resize")
	called := false
	// Track whether non-health requests reach the wrapped handler.
	h := NewHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusAccepted)
	}))
	// Both root /healthz and prefixed <basePath>/healthz must bypass user logic.
	for _, path := range []string{"/healthz", "/fn/resize/healthz"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		// Readiness probes must always succeed with JSON ok:true.
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
			t.Fatalf("%s: got %d %q", path, rec.Code, rec.Body.String())
		}
	}
	// Health probes must never execute user handler code.
	if called {
		t.Fatal("user handler was invoked for /healthz")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/fn/resize", strings.NewReader("{}")))
	// Non-health paths must forward to the wrapped handler.
	if !called || rec.Code != http.StatusAccepted {
		t.Fatalf("expected user handler 202, got called=%v code=%d", called, rec.Code)
	}
}

// TestHealthUsesMinionBasePath verifies fallback to MINION_BASE_PATH when FUNCTION_BASE_PATH is unset.
func TestHealthUsesMinionBasePath(t *testing.T) {
	t.Setenv("FUNCTION_BASE_PATH", "")
	t.Setenv("MINION_BASE_PATH", "app/hook/")
	// Return 418 for any request that bypasses health interception.
	h := NewHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/app/hook/healthz", nil))
	// HEAD probes must succeed with an empty body.
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("got %d body=%q", rec.Code, rec.Body.String())
	}
}

// TestJSONHandlerSuccess tests typed JSON decoding and empty-body invocations.
func TestJSONHandlerSuccess(t *testing.T) {
	handler := newTestGreetHandler()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"hostlier"}`)))
	var got greetResponse
	// Verify JSON encoding of typed output.
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.Greeting != "hello hostlier" {
		t.Fatalf("unexpected ok response: %d %q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	// Parameterless POST invocations must succeed cleanly.
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "hello world") {
		t.Fatalf("unexpected empty body response: %d %q", rec.Code, rec.Body.String())
	}
}

// TestJSONHandlerErrors verifies malformed JSON, oversized bodies, HTTPError redaction and methods.
func TestJSONHandlerErrors(t *testing.T) {
	handler := newTestGreetHandler()
	// Exercise each rejected request class with its expected status and body substring.
	cases := []struct {
		method, body, wantSub, forbidSub string
		status                           int
	}{
		{http.MethodPost, "{bad", "invalid JSON", "", http.StatusBadRequest},
		{http.MethodPost, `{"name":"` + strings.Repeat("a", 128) + `"}`, "too large", "", http.StatusRequestEntityTooLarge},
		{http.MethodPost, `{"name":"bad"}`, "invalid name", "", http.StatusUnprocessableEntity},
		{http.MethodPost, `{"name":"boom"}`, "internal error", "password", http.StatusInternalServerError},
		{http.MethodDelete, "", "method not allowed", "", http.StatusMethodNotAllowed},
	}
	// Assert every error response matches its status and redaction contract.
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(tc.method, "/", strings.NewReader(tc.body)))
		// Verify status code, expected message and absence of leaked secrets.
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.wantSub) || (tc.forbidSub != "" && strings.Contains(rec.Body.String(), tc.forbidSub)) {
			t.Fatalf("%s %s: got %d %q", tc.method, tc.body, rec.Code, rec.Body.String())
		}
	}
}

// TestServeListenerGracefulShutdown starts a real listener, serves traffic and shuts down cleanly.
func TestServeListenerGracefulShutdown(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	// Ephemeral loopback binding must succeed in the test environment.
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	// Echo the submitted JSON message field.
	handler := NewHandler(JSON(func(_ context.Context, in map[string]string) (map[string]string, error) {
		return map[string]string{"echo": in["msg"]}, nil
	}))
	// Run the HTTP server in a background goroutine.
	go func() {
		done <- serveListener(ctx, listener, handler, 2*time.Second)
	}()
	verifyLiveFunctionServer(t, "http://"+listener.Addr().String())
	cancel()
	// Shutdown must finish cleanly with nil error.
	select {
	// Confirm clean shutdown return value.
	case err := <-done:
		// Propagate unexpected server errors.
		if err != nil {
			t.Fatalf("serveListener error: %v", err)
		}
	// Fail fast if shutdown deadlocks.
	case <-time.After(3 * time.Second):
		t.Fatal("graceful shutdown timed out")
	}
}

// verifyLiveFunctionServer exercises /healthz and a typed POST against a live TCP server.
func verifyLiveFunctionServer(t *testing.T, addr string) {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Get(addr + "/healthz")
	// Server must answer readiness probes over TCP.
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	// Health endpoint must return HTTP 200.
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("want 200, got %d", resp.StatusCode)
	}
	resp, err = client.Post(addr+"/", "application/json", strings.NewReader(`{"msg":"hi"}`))
	// Server must handle function invocations cleanly.
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]string
	err = json.NewDecoder(resp.Body).Decode(&body)
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	// Typed JSON response must echo the submitted field.
	if err != nil || body["echo"] != "hi" {
		t.Fatalf("unexpected body: %v %v", body, err)
	}
}
