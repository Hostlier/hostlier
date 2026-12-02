package transport

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	pb "hostlier/internal/controlrpc"
	"hostlier/internal/controlrpc/controlrpcconnect"
)

type sdkFixture struct {
	controlrpcconnect.UnimplementedControllerHandler
	api http.Handler
}

func newTestServer(t *testing.T, api http.Handler) *httptest.Server {
	t.Helper()
	_, handler := controlrpcconnect.NewControllerHandler(sdkFixture{api: api})
	server := httptest.NewUnstartedServer(handler)
	server.EnableHTTP2 = true
	server.StartTLS()
	return server
}

func (f sdkFixture) reply(method, path string, headers http.Header, body []byte) ([]byte, error) {
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	r.Header = headers.Clone()
	w := httptest.NewRecorder()
	f.api.ServeHTTP(w, r)
	if w.Code != 200 {
		var result struct {
			Error struct{ Code, Message string }
		}
		_ = json.Unmarshal(w.Body.Bytes(), &result)
		err := connect.NewError(connect.CodeFailedPrecondition, errors.New(result.Error.Message))
		err.Meta().Set("hostlier-error-code", result.Error.Code)
		return nil, err
	}
	return w.Body.Bytes(), nil
}

func (f sdkFixture) Command(ctx context.Context, in *connect.Request[pb.CommandRequest]) (*connect.Response[pb.CommandReply], error) {
	data, err := f.reply(in.Msg.Method, in.Msg.Route, in.Header(), in.Msg.JsonBody)
	return connect.NewResponse(&pb.CommandReply{JsonBody: data}), err
}

func (f sdkFixture) WatchOperation(ctx context.Context, in *connect.Request[pb.EventRequest], out *connect.ServerStream[pb.Event]) error {
	data, err := f.reply("GET", "/v1/operations/"+in.Msg.OperationId+"/events", in.Header(), nil)
	if err != nil {
		return err
	}
	return out.Send(&pb.Event{Kind: "operation", JsonData: data})
}

func (f sdkFixture) WatchJob(ctx context.Context, in *connect.Request[pb.JobRequest], out *connect.ServerStream[pb.Event]) error {
	data, err := f.reply("GET", in.Msg.Route, in.Header(), nil)
	if err != nil {
		return err
	}
	return out.Send(&pb.Event{Kind: "receipt", JsonData: data})
}

// Resume the same purge across both forms of disconnect observed on sslip.
func TestWatchResumesAfterCaddyReload(t *testing.T) {
	var watches atomic.Int32
	_, rpc := controlrpcconnect.NewControllerHandler(sdkFixture{api: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/email/session":
			_ = json.NewEncoder(w).Encode(map[string]string{"epoch": strings.Repeat("a", 64)})
		case "/v1/operations/test/events":
			_, _ = w.Write([]byte(`{"id":"test","action":"delete","purge":true,"status":"succeeded"}`))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	})})
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == RPCPrefix+"WatchOperation" {
			switch watches.Add(1) {
			case 1: // Close without a grpc-status trailer.
				w.Header().Set("Content-Type", "application/grpc")
				return
			case 2: // net/http sends RST_STREAM(INTERNAL_ERROR) on handler abort.
				w.Header().Set("Content-Type", "application/grpc")
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			}
		}
		rpc.ServeHTTP(w, r)
	}))
	s.EnableHTTP2 = true
	s.StartTLS()
	defer s.Close()
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	a := NewDirect(s.URL, "test", key, s.Client())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var result struct{ Status string }
	if err := a.Await(ctx, "operation", "test", OperationRoute("test"), &result); err != nil || result.Status != "succeeded" || watches.Load() != 3 {
		t.Fatal(err, result, watches.Load())
	}
}

func TestDirectAPIRejectsBearerOnlyAndPublicCredentialFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "credential.json")
	if err := os.WriteFile(path, []byte(`{"controllerUrl":"https://controller.example.com","credential":"bearer-only"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(path); err == nil {
		t.Fatal("accepted bearer-only credential")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := New(path); err == nil {
		t.Fatal("accepted publicly readable credential")
	}
}

func TestDirectAPIWorkflowUsesDurablePlanning(t *testing.T) {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	epoch := strings.Repeat("a", 64)
	var calls []string
	server := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/email/session" {
			_ = json.NewEncoder(w).Encode(map[string]string{"epoch": epoch})
			return
		}
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/planning":
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "job-1", "status": "running"})
		case "GET /v1/planning/job-1":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "job-1", "status": "completed", "plan": map[string]string{"id": "plan-1", "fingerprint": "fingerprint-1"}})
		default:
			t.Errorf("unexpected planning route: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	a := NewDirect(server.URL, "token", private, server.Client())
	plan, err := a.ReviewedPlan(context.Background(), map[string]any{"spec": map[string]any{"workflow": map[string]any{"steps": []any{}}}}, true)
	if err != nil || plan.ID != "plan-1" || plan.Fingerprint != "fingerprint-1" {
		t.Fatal("workflow planning failed", plan, err)
	}
	if len(calls) != 2 || calls[0] != "POST /v1/planning" || calls[1] != "GET /v1/planning/job-1" {
		t.Fatal("workflow bypassed durable planning", calls)
	}
}
