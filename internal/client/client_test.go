package client

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"connectrpc.com/connect"
	pb "hostlier/internal/controlrpc"
	"hostlier/internal/fleet"
)

func okCommand(t *testing.T, wantToken string) func(context.Context, *connect.Request[pb.CommandRequest]) (*connect.Response[pb.CommandReply], error) {
	return func(_ context.Context, r *connect.Request[pb.CommandRequest]) (*connect.Response[pb.CommandReply], error) {
		if wantToken != "" && r.Header().Get("Authorization") != "Bearer "+wantToken {
			t.Error("missing credential")
		}
		if r.Msg.Method != "GET" || r.Msg.Route != "/health" {
			t.Errorf("unexpected logical route %s %s", r.Msg.Method, r.Msg.Route)
		}
		return connect.NewResponse(&pb.CommandReply{JsonBody: []byte(`{"ok":true}`)}), nil
	}
}

// TestHTTPSAndPrivateCA verifies HTTPS origin restrictions, certificate trust and gRPC credential delivery.
func TestHTTPSAndPrivateCA(t *testing.T) {
	// Exercise URL forms that could expose credentials or bypass the HTTPS origin restriction.
	for _, address := range []string{"http://example.com", "https://u:p@example.com", "https://example.com/path", "https://example.com/?token=secret", "https://example.com/#x"} {
		if _, e := ControllerURL(address); e == nil {
			t.Errorf("accepted %s", address)
		}
	}
	server, ca := grpcServer(t, &fakeController{command: okCommand(t, "credential")}, nil)
	c, e := New(Options{URL: server.URL, Token: "credential"})
	if e != nil {
		t.Fatal(e)
	}
	var result map[string]bool
	// An untrusted server certificate must fail verified HTTPS.
	if c.Request(context.Background(), "GET", "/health", nil, &result) == nil {
		t.Fatal("untrusted test certificate accepted")
	}
	c, e = New(Options{URL: server.URL, CAFile: ca, Token: "credential"})
	if e != nil {
		t.Fatal(e)
	}
	// The same server succeeds only after its CA is trusted, and only over gRPC.
	if e = c.Request(context.Background(), "GET", "/health", nil, &result); e != nil || !result["ok"] {
		t.Fatalf("trusted gRPC request: %v %#v", e, result)
	}
	// Reject a network-path reference that could target another authority.
	if e = c.Request(context.Background(), "GET", "//attacker.invalid", nil, &result); e == nil {
		t.Fatal("authority path accepted")
	}
}

// TestForgedControllerTLSRejectsCredentials simulates a network route to a different TLS server.
func TestForgedControllerTLSRejectsCredentials(t *testing.T) {
	legitimate, ca := grpcServer(t, &fakeController{command: okCommand(t, "")}, nil)
	var received atomic.Bool
	identity, err := fleet.Generate()
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := tls.X509KeyPair([]byte(identity.Certificate), []byte(identity.PrivateKey))
	if err != nil {
		t.Fatal(err)
	}
	forged, _ := grpcServerWith(t, &fakeController{command: okCommand(t, "")}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				received.Store(true)
			}
			next.ServeHTTP(w, r)
		})
	}, &certificate)
	c, err := New(Options{URL: legitimate.URL, CAFile: ca, Token: "credential"})
	if err != nil {
		t.Fatal(err)
	}
	// Keep the URL and trusted CA fixed while an attacker redirects only the network connection.
	transport := c.HTTP.Transport.(*http.Transport)
	transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", forged.Listener.Addr().String())
	}
	var result map[string]bool
	if err := c.Request(context.Background(), "GET", "/health", nil, &result); err == nil {
		t.Fatal("forged TLS controller accepted")
	}
	if received.Load() {
		t.Fatal("credential reached forged controller")
	}
}

// TestUnixTransport verifies local administration uses gRPC over its explicit Unix socket.
func TestUnixTransport(t *testing.T) {
	socket := unixGRPCServer(t, &fakeController{command: okCommand(t, "")})
	c, e := New(Options{SocketPath: socket})
	if e != nil {
		t.Fatal(e)
	}
	var result map[string]bool
	if e = c.Request(context.Background(), "GET", "/health", nil, &result); e != nil || !result["ok"] {
		t.Fatalf("unix gRPC request: %v", e)
	}
}

// TestControllerErrorsKeepApplicationCodes preserves typed controller failures across gRPC.
func TestControllerErrorsKeepApplicationCodes(t *testing.T) {
	server, ca := grpcServer(t, &fakeController{command: func(context.Context, *connect.Request[pb.CommandRequest]) (*connect.Response[pb.CommandReply], error) {
		return nil, controllerError(connect.CodePermissionDenied, "SCOPE_DENIED", "Request is outside this credential's permissions")
	}}, nil)
	c, err := New(Options{URL: server.URL, CAFile: ca})
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Request(context.Background(), "GET", "/v1/secrets", nil, nil); !eventErrorCode(err, "SCOPE_DENIED") {
		t.Fatalf("expected SCOPE_DENIED, got %v", err)
	}
}

// TestProfilesKeepCredentialsSeparateAndPrivate checks owner-only credential files and complete local disconnection.
func TestProfilesKeepCredentialsSeparateAndPrivate(t *testing.T) {
	store := NewStore(t.TempDir())
	if e := store.Save("prod", "https://controller.example.com", "client", "secret-token"); e != nil {
		t.Fatal(e)
	}
	metadata, _ := os.ReadFile(filepath.Join(store.Home, "profiles.json"))
	if strings.Contains(string(metadata), "secret-token") {
		t.Fatal("credential leaked into metadata")
	}
	info, _ := os.Stat(filepath.Join(store.Home, "credentials.json"))
	if info.Mode().Perm() != 0600 {
		t.Fatal("credential mode", info.Mode())
	}
	profile, e := store.Get("")
	if e != nil || profile.Token != "secret-token" {
		t.Fatalf("profile retrieval: %v", e)
	}
	if e = store.Remove(""); e != nil {
		t.Fatal(e)
	}
	if _, e = store.Get(""); e == nil {
		t.Fatal("disconnected profile remains")
	}
}
