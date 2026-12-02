// Package transport implements signed Ed25519 device authentication, native gRPC
// controller commands, and resumable server-stream observation for the Go Cloud SDK.
package transport

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// MaxDocument is Hostlier's 1 MiB request payload ceiling.
const MaxDocument = 1024 * 1024

// Result carries a raw JSON controller reply and optional diagnostic stderr.
type Result struct{ Stdout, Stderr string }

// Client calls controller routes using signed device credentials or a local Unix socket.
type Client struct {
	origin string
	token  string
	key    ed25519.PrivateKey
	http   *http.Client
	local  bool
}

// Failure preserves structured controller error codes across transport boundaries.
type Failure struct {
	Code, Message string
	Cause         error
}

func (e *Failure) Error() string { return e.Code + ": " + e.Message }
func (e *Failure) Unwrap() error { return e.Cause }

// PlanRejectedError marks definitive pre-approval rejections safe to clear locally.
type PlanRejectedError struct{ Err error }

func (e *PlanRejectedError) Error() string { return e.Err.Error() }
func (e *PlanRejectedError) Unwrap() error { return e.Err }

// Plan is the controller's reviewed deployment plan handle.
type Plan struct{ ID, Fingerprint string }

// Operation summarizes a watched controller operation completion.
type Operation struct {
	Status, Name, Kind, Action string
	RunID                      string `json:"runId"`
	Error                      *struct{ Code, Message string }
}

// New loads a private device-v1 credential file and opens an HTTP/2 controller client.
func New(credentialFile string) (*Client, error) {
	if credentialFile == "" {
		return nil, errors.New("credential file is required for direct controller access")
	}
	info, err := os.Lstat(credentialFile)
	if err != nil {
		return nil, fmt.Errorf("inspect controller credential file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 8192 {
		return nil, errors.New("credential file must be a private regular file")
	}
	raw, err := os.ReadFile(credentialFile)
	if err != nil {
		return nil, fmt.Errorf("read controller credential file: %w", err)
	}
	var file struct {
		ControllerURL string `json:"controllerUrl"`
		Credential    string `json:"credential"`
	}
	if json.Unmarshal(raw, &file) != nil {
		return nil, errors.New("invalid controller credential file")
	}
	u, err := url.Parse(file.ControllerURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || strings.HasSuffix(u.Host, ".") {
		return nil, errors.New("controller URL must be an HTTPS origin")
	}
	if !strings.HasPrefix(file.Credential, "device-v1:") {
		return nil, errors.New("controller credential must be a signed device credential")
	}
	decoded, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(file.Credential, "device-v1:"))
	var device struct {
		Token      string `json:"token"`
		PrivateKey string `json:"privateKey"`
	}
	if err != nil || json.Unmarshal(decoded, &device) != nil || device.Token == "" {
		return nil, errors.New("invalid signed controller credential")
	}
	key, err := base64.RawStdEncoding.DecodeString(device.PrivateKey)
	if err != nil || len(key) != ed25519.PrivateKeySize {
		return nil, errors.New("invalid signed controller credential")
	}
	if !bytes.Equal(ed25519.NewKeyFromSeed(key[:ed25519.SeedSize]), key) {
		return nil, errors.New("invalid signed controller credential")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP2(true)
	transport.HTTP2 = &http.HTTP2Config{SendPingTimeout: 30 * time.Second, PingTimeout: 10 * time.Second}
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	return &Client{
		origin: u.String(),
		token:  device.Token,
		key:    ed25519.PrivateKey(key),
		http: &http.Client{
			Transport:     transport,
			Timeout:       30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// NewSocket opens an unencrypted HTTP/2 client over an owner-only controller Unix socket.
func NewSocket(socketPath string) (*Client, error) {
	info, err := os.Lstat(socketPath)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSocket == 0 || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("Hostlier controller socket must be private")
	}
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	transport := &http.Transport{
		Protocols: protocols,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
		},
	}
	return &Client{
		origin: "http://unix",
		local:  true,
		http: &http.Client{
			Transport:     transport,
			Timeout:       30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// Origin returns the configured HTTPS controller origin (or http://unix for sockets).
func (c *Client) Origin() string { return c.origin }

// Close releases idle connections on the underlying HTTP transport.
func (c *Client) Close() {
	if c != nil && c.http != nil {
		c.http.CloseIdleConnections()
	}
}

// RequestID generates a random 128-bit hex identifier for idempotent requests and nonces.
func RequestID() string {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(id[:])
}

// PlanAndApply creates a reviewed plan and executes its approved apply operation.
func (c *Client) PlanAndApply(ctx context.Context, spec map[string]any, action string) (Result, error) {
	body := map[string]any{"spec": spec}
	if action != "" {
		body["action"] = action
	}
	plan, err := c.ReviewedPlan(ctx, body, spec["workflow"] != nil)
	if err != nil {
		var failure *Failure
		if errors.As(err, &failure) && (failure.Code == "INVALID_CONFIG" || failure.Code == "IMAGE_RESOLUTION" || failure.Code == "REGISTRY_CREDENTIALS" || failure.Code == "CONTROLLER_MODE") {
			return Result{}, &PlanRejectedError{Err: err}
		}
		return Result{}, err
	}
	if plan.ID == "" || plan.Fingerprint == "" {
		return Result{}, errors.New("controller returned an incomplete deployment plan")
	}
	return c.ApproveAndWait(ctx, "POST", "/v1/plans/"+url.PathEscape(plan.ID)+"/apply", map[string]any{"approved": true, "fingerprint": plan.Fingerprint, "requestId": RequestID()})
}

// ReviewedPlan requests a synchronous or durable workflow plan from the controller.
func (c *Client) ReviewedPlan(ctx context.Context, body map[string]any, workflow bool) (Plan, error) {
	var plan Plan
	if !workflow {
		return plan, c.Request(ctx, "POST", "/v1/plans", body, &plan)
	}
	request := map[string]any{"requestId": RequestID(), "request": body}
	var planning struct {
		ID     string                          `json:"id"`
		Status string                          `json:"status"`
		Plan   Plan                            `json:"plan"`
		Error  *struct{ Code, Message string } `json:"error"`
	}
	for {
		err := c.Request(ctx, "POST", "/v1/planning", request, &planning)
		if failure, ok := err.(*Failure); ok && failure.Code == "CONNECTION" {
			if err := Pause(ctx); err != nil {
				return plan, err
			}
			continue
		}
		if err != nil {
			return plan, err
		}
		break
	}
	if planning.ID == "" {
		return plan, errors.New("controller returned no planning receipt")
	}
	id := planning.ID
	if planning.Status == "queued" || planning.Status == "running" {
		if err := c.Await(ctx, "receipt", id, "/v1/planning/"+url.PathEscape(id), &planning); err != nil {
			return plan, err
		}
	}
	if planning.Error != nil {
		return plan, &Failure{Code: planning.Error.Code, Message: planning.Error.Message}
	}
	if planning.Status != "completed" {
		return plan, errors.New("controller planning requires recovery")
	}
	return planning.Plan, nil
}

// Pause waits one second between stream or planning retries unless ctx is cancelled.
func Pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Second):
		return nil
	}
}

// ApproveAndWait submits an approval, executes it, and waits for operation completion.
func (c *Client) ApproveAndWait(ctx context.Context, method, path string, body any) (Result, error) {
	receipt, _, err := c.ApproveOperation(ctx, method, path, body)
	return receipt, err
}

// ApproveOperation executes an approved action and watches its resulting operation to completion.
func (c *Client) ApproveOperation(ctx context.Context, method, path string, body any) (Result, Operation, error) {
	receipt, err := c.Approve(ctx, method, path, body)
	var operation Operation
	if err != nil {
		return receipt, operation, err
	}
	var accepted struct {
		OperationID string `json:"operationId"`
	}
	if json.Unmarshal([]byte(receipt.Stdout), &accepted) != nil || accepted.OperationID == "" {
		return receipt, operation, errors.New("controller returned no operation receipt")
	}
	if err := c.Await(ctx, "operation", accepted.OperationID, OperationRoute(accepted.OperationID), &operation); err != nil {
		return receipt, operation, err
	}
	switch operation.Status {
	case "succeeded":
		return receipt, operation, nil
	case "failed", "cancelled", "interrupted", "needs_attention", "superseded":
		if operation.Error != nil && operation.Error.Code != "" {
			return receipt, operation, &Failure{Code: operation.Error.Code, Message: operation.Error.Message}
		}
		return receipt, operation, fmt.Errorf("Hostlier operation %s", operation.Status)
	default:
		return receipt, operation, errors.New("controller returned an unknown operation status")
	}
}

// Approve submits an action through the controller approval ceremony (or directly over a local socket).
func (c *Client) Approve(ctx context.Context, method, path string, body any) (Result, error) {
	if c.local {
		return c.Result(ctx, method, path, body)
	}
	var approval struct {
		ID        string `json:"id"`
		Status    string `json:"status"`
		ExpiresAt int64  `json:"expiresAt"`
	}
	if err := c.Request(ctx, "POST", "/v1/approvals", map[string]any{"method": method, "path": path, "body": body}, &approval); err != nil {
		return Result{}, err
	}
	if approval.ID == "" {
		return Result{}, errors.New("controller returned no approval receipt")
	}
	if approval.Status == "pending" {
		if err := c.Await(ctx, "receipt", approval.ID, "/v1/approvals/"+url.PathEscape(approval.ID), &approval); err != nil {
			return Result{}, err
		}
	}
	if approval.Status != "approved" && approval.Status != "completed" {
		return Result{}, fmt.Errorf("controller approval %s requires owner review: %s", approval.Status, approval.ID)
	}
	var output json.RawMessage
	execute := "/v1/approvals/" + url.PathEscape(approval.ID) + "/execute"
	err := c.Request(ctx, "POST", execute, map[string]any{}, &output)
	if failure, ok := err.(*Failure); ok && failure.Code == "CONNECTION" {
		err = c.Request(ctx, "POST", execute, map[string]any{}, &output)
	}
	if err != nil {
		return Result{}, err
	}
	return Result{Stdout: string(output)}, nil
}

// Result invokes a controller route and returns the raw JSON body in Result.Stdout.
func (c *Client) Result(ctx context.Context, method, path string, body any) (Result, error) {
	var output json.RawMessage
	if err := c.Request(ctx, method, path, body, &output); err != nil {
		return Result{}, err
	}
	return Result{Stdout: string(output)}, nil
}

// Request sends one signed JSON request through the controller's gRPC Command RPC.
func (c *Client) Request(ctx context.Context, method, path string, body any, output any) error {
	if !strings.HasPrefix(path, "/v1/") || strings.HasPrefix(path, "//") {
		return errors.New("invalid controller API path")
	}
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return err
		}
		if len(data) > MaxDocument {
			return errors.New("controller request exceeds 1 MiB")
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.origin+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if err := c.sign(req, data); err != nil {
		return err
	}
	return c.command(ctx, req, data, output)
}

func (c *Client) sign(request *http.Request, body []byte) error {
	if c.local {
		return nil
	}
	epochRequest, err := http.NewRequestWithContext(request.Context(), "GET", c.origin+"/v1/email/session", nil)
	if err != nil {
		return err
	}
	var session struct {
		Epoch string `json:"epoch"`
	}
	if err := c.command(request.Context(), epochRequest, nil, &session); err != nil {
		return err
	}
	if len(session.Epoch) != 64 {
		return errors.New("controller returned no valid device session")
	}
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	nonce := RequestID() + RequestID()
	hash := sha256.Sum256(body)
	message := strings.Join([]string{"hostlier-device-v1", session.Epoch, request.Method, request.URL.RequestURI(), timestamp, nonce, hex.EncodeToString(hash[:])}, "\x00")
	request.Header.Set("Authorization", "Bearer "+c.token)
	request.Header.Set("X-Hostlier-Epoch", session.Epoch)
	request.Header.Set("X-Hostlier-Time", timestamp)
	request.Header.Set("X-Hostlier-Nonce", nonce)
	request.Header.Set("X-Hostlier-Signature", base64.RawStdEncoding.EncodeToString(ed25519.Sign(c.key, []byte(message))))
	return nil
}
