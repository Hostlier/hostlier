package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"hostlier/internal/controlrpc"
	"hostlier/internal/model"
)

// ControllerURL validates a credential-free HTTPS origin before any remote request.
func ControllerURL(value string) (string, error) { return model.ControllerURL(value) }

// New constructs the CLI's only controller transport: native gRPC over verified
// HTTPS (HTTP/2) or the protected Unix socket (h2c). There is no HTTP JSON fallback;
// every request travels as a Controller.Command or a watch RPC.
func New(options Options) (*Client, error) {
	token, deviceKey, err := decodeDeviceCredential(options.Token)
	// Propagate failure rather than continuing with incomplete or unverified state.
	if err != nil {
		return nil, err
	}
	transport, base, err := controlrpc.NewHTTPTransport(options.URL, options.SocketPath, options.CAFile)
	if err != nil {
		return nil, err
	}
	transport.HTTP2 = &http.HTTP2Config{SendPingTimeout: 30 * time.Second, PingTimeout: 10 * time.Second}
	transport.Protocols = new(http.Protocols)
	if options.SocketPath != "" {
		transport.Protocols.SetUnencryptedHTTP2(true)
	} else {
		transport.Protocols.SetHTTP2(true)
	}
	target := base
	if options.SocketPath != "" {
		target = "unix:" + options.SocketPath
	}
	timeout := options.Timeout
	// Apply the normal request deadline when the caller has not supplied one.
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	// Refuse redirects so bearer credentials cannot be forwarded to another origin.
	return &Client{HTTP: &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}, URL: base, Token: token, deviceKey: deviceKey, Target: target}, nil
}

// NewGRPC is retained for existing callers; every client is gRPC-only.
func NewGRPC(options Options) (*Client, error) { return New(options) }

// Request sends one bounded, signed Controller.Command RPC and decodes its JSON reply.
func (c *Client) Request(ctx context.Context, method, path string, body any, result any) error {
	// Reject path forms that could override the configured server authority.
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return model.Err("API_PATH", "Invalid API path")
	}
	var data []byte
	var e error
	// Encode a body only for requests that carry a payload.
	if body != nil {
		data, e = json.Marshal(body)
		// Stop before transmission if the payload cannot be serialized.
		if e != nil {
			return e
		}
	}
	// The logical request carries only method, route and the exact signed body; it is never sent as HTTP.
	req, e := http.NewRequestWithContext(ctx, method, c.URL+path, bytes.NewReader(data))
	// Return request-construction failures before any network activity.
	if e != nil {
		return e
	}
	// Attach the credential only when this client has been enrolled.
	if err := c.authorizeRequest(req, data); err != nil {
		return err
	}
	return c.rpcCommand(req, data, result, false)
}

// RequestID generates an unpredictable identity for safely replayable mutations.
func RequestID() string {
	data := make([]byte, 16)
	// Fail immediately if cryptographic randomness is unavailable.
	if _, e := rand.Read(data); e != nil {
		panic(e)
	}
	return hex.EncodeToString(data)
}

// requestTransport grants long-running RPCs their bounded operation timeout.
func (c *Client) requestTransport(method, path string) *http.Client {
	httpClient := c.HTTP
	// Root inspection and verified release staging may outlive an ordinary read.
	route, _, _ := strings.Cut(path, "?")
	if method == "GET" && (route == "/v1/controller/update/plan" || route == "/v1/controller/migration/plan") {
		bounded := *c.HTTP
		bounded.Timeout = 15 * time.Minute
		return &bounded
	}
	// Give backup creation, approved execution and artifact pulls a bounded maintenance deadline.
	if method == "POST" && longRunningPost(route) {
		bounded := *c.HTTP
		bounded.Timeout = MaintenanceRequestTimeout
		httpClient = &bounded
	}
	return httpClient
}

// MaintenanceRequestTimeout bounds RPCs that stream multi-GB backups or run approved maintenance.
const MaintenanceRequestTimeout = 2 * time.Hour

// longRunningPost identifies durable work that may stream multi-GB data before replying.
func longRunningPost(route string) bool {
	switch {
	case strings.HasPrefix(route, "/v1/resources/") && strings.HasSuffix(route, "/backups"):
		return true
	case strings.HasPrefix(route, "/v1/approvals/") && strings.HasSuffix(route, "/execute"):
		return true
	case strings.HasSuffix(route, "/artifacts/pull"):
		return true
	case strings.HasSuffix(route, "/packages/pull"):
		return true
	case strings.HasPrefix(route, "/v1/apps/") && (strings.Contains(route, "/backups") || strings.Contains(route, "/volumes/")):
		return true
	}
	return false
}

// responseLimit reserves larger replies for approved execution and workflow history.
func responseLimit(path string) int64 {
	route, _, _ := strings.Cut(path, "?")
	// Shared deployment histories wrap legacy four-MiB receipts with event metadata.
	if strings.HasPrefix(route, "/v1/workflow-runs/") {
		return 8 << 20
	}
	// Approved actions and legacy metadata exports have their own larger bounded response contract.
	if strings.HasSuffix(route, "/export") || strings.HasSuffix(route, "/execute") {
		return 90 << 20
	}
	return 4 << 20
}
