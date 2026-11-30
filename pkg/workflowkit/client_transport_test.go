package workflowkit

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	pb "hostlier/internal/controlrpc"
)

// TestWorkflowClientNativeSignedConnection checks the shipped SDK against a real HTTP/2 gRPC exchange.
func TestWorkflowClientNativeSignedConnection(t *testing.T) {
	public, key, err := ed25519.GenerateKey(rand.Reader)
	// The fixture uses the same signed device key format as exported controller credentials.
	if err != nil {
		t.Fatal(err)
	}
	epoch := strings.Repeat("a", 64)
	// Serve native RPC discovery and signed requests over real HTTP/2.
	handler := connect.NewUnaryHandler("/hostlier.control.v1.Controller/Command", func(ctx context.Context, request *connect.Request[pb.CommandRequest]) (*connect.Response[pb.CommandReply], error) {
		// Session discovery is deliberately unsigned and does not execute application work.
		if request.Msg.Route == "/v1/email/session" {
			return connect.NewResponse(&pb.CommandReply{JsonBody: []byte(`{"epoch":"` + epoch + `"}`)}), nil
		}
		// Every management call must carry a signature over its actual logical route and body.
		if err := verifySDKRequest(request, public, epoch); err != nil {
			return nil, connect.NewError(connect.CodeUnauthenticated, err)
		}
		return connect.NewResponse(&pb.CommandReply{JsonBody: []byte(`{"id":"run","status":"running"}`)}), nil
	})
	server := httptest.NewUnstartedServer(handler)
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	client := exportedSDKClient(t, server.URL, key)
	client.transport.(*signedTransport).http = server.Client()
	run, err := client.Status(context.Background(), "run")
	// A signed request must survive the native protobuf transport and typed SDK decode.
	if err != nil || run.ID != "run" || run.Status != "running" {
		t.Fatal(run, err)
	}
}

// verifySDKRequest verifies the exact signed-device transcript used by the existing controller.
func verifySDKRequest(request *connect.Request[pb.CommandRequest], public ed25519.PublicKey, epoch string) error {
	headers := request.Header()
	// Bearer identity alone must not grant workflow access.
	if headers.Get("Authorization") != "Bearer device-token" || headers.Get("X-Hostlier-Epoch") != epoch {
		return errors.New("missing signed identity")
	}
	sum := sha256.Sum256(request.Msg.JsonBody)
	message := strings.Join([]string{"hostlier-device-v1", epoch, request.Msg.Method, request.Msg.Route, headers.Get("X-Hostlier-Time"), headers.Get("X-Hostlier-Nonce"), hex.EncodeToString(sum[:])}, "\x00")
	signature, err := base64.RawStdEncoding.DecodeString(headers.Get("X-Hostlier-Signature"))
	// Changing any logical request field must invalidate the signature.
	if err != nil || !ed25519.Verify(public, []byte(message), signature) {
		return errors.New("invalid device signature")
	}
	return nil
}

// exportedSDKClient exercises the real credential parser without an additional SDK or CLI subprocess.
func exportedSDKClient(t *testing.T, origin string, key ed25519.PrivateKey) *Client {
	t.Helper()
	device, _ := json.Marshal(map[string]string{"token": "device-token", "privateKey": base64.RawStdEncoding.EncodeToString(key)})
	file, _ := json.Marshal(map[string]string{"controllerUrl": origin, "credential": "device-v1:" + base64.RawStdEncoding.EncodeToString(device)})
	path := filepath.Join(t.TempDir(), "credential.json")
	// Exported credentials must be private regular files, even in test fixtures.
	if err := os.WriteFile(path, file, 0600); err != nil {
		t.Fatal(err)
	}
	client, err := OpenClient(path)
	// Constructing the client loads identity only and must not contact the server.
	if err != nil {
		t.Fatal(err)
	}
	return client
}
