package client

import (
	"context"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"connectrpc.com/connect"
	pb "hostlier/internal/controlrpc"
	"hostlier/internal/controlrpc/controlrpcconnect"
	"hostlier/internal/model"
)

// fakeController implements the Controller service for client transport tests.
type fakeController struct {
	controlrpcconnect.UnimplementedControllerHandler
	command        func(context.Context, *connect.Request[pb.CommandRequest]) (*connect.Response[pb.CommandReply], error)
	watchOperation func(context.Context, *connect.Request[pb.EventRequest], *connect.ServerStream[pb.Event]) error
	watchStatus    func(context.Context, *connect.Request[pb.StatusRequest], *connect.ServerStream[pb.Event]) error
}

func (f *fakeController) Command(ctx context.Context, r *connect.Request[pb.CommandRequest]) (*connect.Response[pb.CommandReply], error) {
	if r.Msg.Route == "/v1/email/session" {
		return connect.NewResponse(&pb.CommandReply{JsonBody: []byte(`{"epoch":"` + epochFixture + `"}`)}), nil
	}
	if f.command == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, nil)
	}
	return f.command(ctx, r)
}

func (f *fakeController) WatchOperation(ctx context.Context, r *connect.Request[pb.EventRequest], s *connect.ServerStream[pb.Event]) error {
	return f.watchOperation(ctx, r, s)
}

func (f *fakeController) WatchStatus(ctx context.Context, r *connect.Request[pb.StatusRequest], s *connect.ServerStream[pb.Event]) error {
	return f.watchStatus(ctx, r, s)
}

const epochFixture = "0000000000000000000000000000000000000000000000000000000000000000"

// grpcServer starts a TLS HTTP/2 server exposing only the native Controller gRPC service,
// rejecting anything that is not gRPC so tests prove the client never falls back to HTTP JSON.
func grpcServer(t *testing.T, svc controlrpcconnect.ControllerHandler, wrap func(http.Handler) http.Handler) (*httptest.Server, string) {
	return grpcServerWith(t, svc, wrap, nil)
}

// grpcServerWith lets a test replace the TLS identity before the listener starts.
func grpcServerWith(t *testing.T, svc controlrpcconnect.ControllerHandler, wrap func(http.Handler) http.Handler, certificate *tls.Certificate) (*httptest.Server, string) {
	t.Helper()
	path, handler := controlrpcconnect.NewControllerHandler(svc)
	mux := http.NewServeMux()
	mux.Handle(path, handler)
	var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 || r.Header.Get("Content-Type") != "application/grpc" {
			t.Errorf("non-gRPC controller request: %s %s %s", r.Proto, r.Method, r.URL.Path)
			http.Error(w, "gRPC required", http.StatusUnsupportedMediaType)
			return
		}
		mux.ServeHTTP(w, r)
	})
	if wrap != nil {
		h = wrap(h)
	}
	server := httptest.NewUnstartedServer(h)
	server.EnableHTTP2 = true
	if certificate != nil {
		server.TLS = &tls.Config{Certificates: []tls.Certificate{*certificate}}
	}
	server.StartTLS()
	t.Cleanup(server.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	return server, ca
}

// unixGRPCServer exposes the Controller service over h2c on a private Unix socket.
func unixGRPCServer(t *testing.T, svc controlrpcconnect.ControllerHandler) string {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "api.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	path, handler := controlrpcconnect.NewControllerHandler(svc)
	mux := http.NewServeMux()
	mux.Handle(path, handler)
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("non-HTTP/2 socket request: %s", r.Proto)
		}
		mux.ServeHTTP(w, r)
	}), Protocols: protocols}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	return socket
}

func controllerError(code connect.Code, appCode, message string) error {
	err := connect.NewError(code, errorString(message))
	err.Meta().Set("hostlier-error-code", appCode)
	if detail, detailErr := connect.NewErrorDetail(&pb.ControllerError{Code: appCode}); detailErr == nil {
		err.AddDetail(detail)
	}
	return err
}

type errorString string

func (e errorString) Error() string { return string(e) }

// eventErrorCode matches stable semantic errors without depending on potentially sensitive provider text.
func eventErrorCode(err error, code string) bool {
	var failure *model.Error
	return errors.As(err, &failure) && failure.Code == code
}
