package workflowkit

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
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	pb "hostlier/internal/controlrpc"
)

// ControllerError preserves public controller codes without exposing signed credentials or private input.
type ControllerError struct {
	Code    string
	Message string
}

// Error exposes only the controller's sanitized diagnostic envelope.
func (e *ControllerError) Error() string { return e.Code + ": " + e.Message }

// signedTransport uses the existing signed-device transcript and native management gRPC endpoint.
type signedTransport struct {
	origin, token string
	key           ed25519.PrivateKey
	http          *http.Client
}

// OpenClient reads an owner-exported Hostlier credential without contacting the controller.
// Create it with hostlier sdk credential export; approval authority remains with the controller.
func OpenClient(credentialFile string) (*Client, error) {
	info, err := os.Lstat(credentialFile)
	// Private credentials must not be loaded through a shared or redirected file.
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 8192 {
		return nil, errors.New("credential file must be a private regular file")
	}
	raw, err := os.ReadFile(credentialFile)
	// A failed read cannot produce a partially authenticated client.
	if err != nil {
		return nil, err
	}
	transport, err := decodeClientCredential(raw)
	// Reject malformed keys and unsupported controller origins before constructing a transport.
	if err != nil {
		return nil, err
	}
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.Proxy, base.ForceAttemptHTTP2 = nil, true
	base.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	// Redirects cannot move signed controller credentials to another origin.
	transport.http = &http.Client{Transport: base, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return NewClient(transport), nil
}

// decodeClientCredential accepts the same exported signed-device format as the controller SDK.
func decodeClientCredential(raw []byte) (*signedTransport, error) {
	var file struct {
		ControllerURL string `json:"controllerUrl"`
		Credential    string `json:"credential"`
	}
	// Unknown or malformed credential content must not acquire a bearer-only fallback.
	if json.Unmarshal(raw, &file) != nil || !strings.HasPrefix(file.Credential, "device-v1:") {
		return nil, errors.New("signed Hostlier device credential required")
	}
	origin, err := url.Parse(file.ControllerURL)
	// All credential traffic is restricted to one explicit HTTPS origin.
	if err != nil || !validClientOrigin(origin) {
		return nil, errors.New("controller URL must be an HTTPS origin")
	}
	data, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(file.Credential, "device-v1:"))
	var device struct {
		Token      string `json:"token"`
		PrivateKey string `json:"privateKey"`
	}
	// The token and signing key belong to the same exported device identity.
	if err != nil || json.Unmarshal(data, &device) != nil || device.Token == "" {
		return nil, errors.New("invalid signed device credential")
	}
	key, err := base64.RawStdEncoding.DecodeString(device.PrivateKey)
	// Reject truncated or inconsistent private keys before signing any request.
	if err != nil || !validClientKey(key) {
		return nil, errors.New("invalid device signing key")
	}
	return &signedTransport{origin: origin.String(), token: device.Token, key: ed25519.PrivateKey(key)}, nil
}

// validClientOrigin prevents credentials reaching a user-selected path, redirect or embedded userinfo.
func validClientOrigin(origin *url.URL) bool {
	return origin.Scheme == "https" && origin.Host != "" && origin.User == nil && origin.Path == "" && origin.RawQuery == "" && origin.Fragment == "" && !strings.HasSuffix(origin.Host, ".")
}

// validClientKey verifies the public half of the exported Ed25519 key against its private seed.
func validClientKey(key []byte) bool {
	return len(key) == ed25519.PrivateKeySize && bytes.Equal(ed25519.NewKeyFromSeed(key[:ed25519.SeedSize]), key)
}

// Request signs the exact logical controller route, body and session epoch before issuing gRPC.
func (t *signedTransport) Request(ctx context.Context, method, path string, input, output any) error {
	// Go cancellation is checked before encoding or fetching a controller session.
	if err := ctx.Err(); err != nil {
		return err
	}
	var data []byte
	var err error
	// Bodyless reads retain the same signing transcript as the existing CLI.
	if input != nil {
		data, err = json.Marshal(input)
	}
	// A request can contain a reviewed deployment graph, but never an unbounded object.
	if err != nil || len(data) > 4<<20 {
		return errors.New("controller request is not bounded JSON")
	}
	// Only fixed SDK management routes may be sent to the native command method.
	if !strings.HasPrefix(path, "/v1/") {
		return errors.New("invalid controller route")
	}
	headers, err := t.headers(ctx, method, path, data)
	// Missing session identity cannot downgrade to an unsigned request.
	if err != nil {
		return err
	}
	return t.command(ctx, method, path, data, headers, output)
}

// headers binds credentials to a fresh server epoch, nonce and exact JSON request bytes.
func (t *signedTransport) headers(ctx context.Context, method, path string, data []byte) (http.Header, error) {
	var session struct {
		Epoch string `json:"epoch"`
	}
	// Session discovery is the only unsigned request made by this transport.
	if err := t.command(ctx, "GET", "/v1/email/session", nil, nil, &session); err != nil {
		return nil, err
	}
	// Session epochs are fixed-size controller identities, not arbitrary signing text.
	if len(session.Epoch) != 64 {
		return nil, errors.New("invalid controller session epoch")
	}
	nonce := make([]byte, 32)
	// A nonce must be unpredictable even when calls share the same timestamp.
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	encodedNonce := hex.EncodeToString(nonce)
	hash := sha256.Sum256(data)
	message := strings.Join([]string{"hostlier-device-v1", session.Epoch, method, path, stamp, encodedNonce, hex.EncodeToString(hash[:])}, "\x00")
	return http.Header{"Authorization": {"Bearer " + t.token}, "X-Hostlier-Epoch": {session.Epoch}, "X-Hostlier-Time": {stamp}, "X-Hostlier-Nonce": {encodedNonce}, "X-Hostlier-Signature": {base64.RawStdEncoding.EncodeToString(ed25519.Sign(t.key, []byte(message)))}}, nil
}

// command shares Hostlier's generated protobuf schema and native gRPC management route.
func (t *signedTransport) command(ctx context.Context, method, path string, data []byte, headers http.Header, output any) error {
	request := connect.NewRequest(&pb.CommandRequest{Method: method, Route: path, JsonBody: data})
	// Signed logical headers are forwarded without changing their request transcript.
	for key, values := range headers {
		request.Header()[key] = values
	}
	client := connect.NewClient[pb.CommandRequest, pb.CommandReply](t.http, t.origin+"/hostlier.control.v1.Controller/Command", connect.WithGRPC(), connect.WithReadMaxBytes(8<<20))
	reply, err := client.CallUnary(ctx, request)
	// Preserve context cancellation for callers using errors.Is.
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Only public controller error metadata is returned to SDK consumers.
	if err != nil {
		return clientRPCError(err)
	}
	// Private result decoding happens only when the caller explicitly supplies a destination.
	if output != nil {
		return json.Unmarshal(reply.Msg.JsonBody, output)
	}
	return nil
}

// clientRPCError keeps approval and authorization failures distinguishable from connection loss.
func clientRPCError(err error) error {
	var rpc *connect.Error
	// Controller-supplied public codes are already sanitized by the management boundary.
	if errors.As(err, &rpc) && rpc.Meta().Get("hostlier-error-code") != "" {
		return &ControllerError{Code: rpc.Meta().Get("hostlier-error-code"), Message: rpc.Message()}
	}
	return &ControllerError{Code: "CONNECTION", Message: "Hostlier controller request failed"}
}
