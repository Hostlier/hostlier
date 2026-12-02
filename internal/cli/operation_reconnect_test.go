package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"hostlier/internal/client"
	pb "hostlier/internal/controlrpc"
	"hostlier/internal/controlrpc/controlrpcconnect"
)

// reconnectController simulates temporary gRPC WatchOperation failures after one durable deployment acceptance.
type reconnectController struct {
	controlrpcconnect.UnimplementedControllerHandler
	approvalBody map[string]any
	plans        atomic.Int32
	applies      atomic.Int32
	streams      atomic.Int32
	invalid      atomic.Bool
}

// Command exposes plan and approval RPCs over native Connect gRPC.
func (c *reconnectController) Command(_ context.Context, r *connect.Request[pb.CommandRequest]) (*connect.Response[pb.CommandReply], error) {
	if r.Header().Get("Authorization") != "Bearer fixture-token" {
		c.invalid.Store(true)
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("unauthorized"))
	}
	method, route, body := r.Msg.Method, r.Msg.Route, r.Msg.JsonBody
	if method == "POST" && route == "/v1/approvals" {
		var req struct {
			Body map[string]any `json:"body"`
		}
		_ = json.Unmarshal(body, &req)
		c.approvalBody = req.Body
		out, _ := json.Marshal(map[string]string{"id": "fixture", "status": "approved"})
		return connect.NewResponse(&pb.CommandReply{JsonBody: out}), nil
	}
	if method == "POST" && route == "/v1/approvals/fixture/execute" {
		route = "/v1/plans/plan/apply"
	}
	switch method + " " + route {
	case "POST /v1/plans":
		c.plans.Add(1)
		return connect.NewResponse(&pb.CommandReply{JsonBody: []byte(`{"id":"plan","fingerprint":"approved"}`)}), nil
	case "POST /v1/plans/plan/apply":
		c.applies.Add(1)
		return connect.NewResponse(&pb.CommandReply{JsonBody: []byte(`{"operationId":"job"}`)}), nil
	default:
		c.invalid.Store(true)
		return nil, connect.NewError(connect.CodeNotFound, errors.New("not found"))
	}
}

// WatchOperation drops the first stream after one log event, fails the second transiently, then completes cleanly.
func (c *reconnectController) WatchOperation(_ context.Context, r *connect.Request[pb.EventRequest], stream *connect.ServerStream[pb.Event]) error {
	if r.Header().Get("Authorization") != "Bearer fixture-token" || r.Msg.OperationId != "job" {
		c.invalid.Store(true)
		return connect.NewError(connect.CodeUnauthenticated, errors.New("unauthorized"))
	}
	attempt := c.streams.Add(1)
	cursor := "job:7"
	if attempt == 1 {
		cursor = ""
	}
	if r.Msg.Cursor != cursor {
		c.invalid.Store(true)
	}
	if attempt == 2 {
		return connect.NewError(connect.CodeUnavailable, errors.New("temporarily unavailable"))
	}
	if err := stream.Send(&pb.Event{
		Kind:     "log",
		Cursor:   "job:7",
		JsonData: []byte(`{"operationId":"job","sequence":7,"message":"Provisioning"}`),
	}); err != nil {
		return err
	}
	if attempt == 1 {
		return connect.NewError(connect.CodeUnavailable, errors.New("stream disconnected mid-operation"))
	}
	if err := stream.Send(&pb.Event{
		Kind:     "log",
		Cursor:   "job:8",
		JsonData: []byte(`{"operationId":"job","sequence":8,"message":"Ready"}`),
	}); err != nil {
		return err
	}
	return stream.Send(&pb.Event{
		Kind:     "operation",
		JsonData: []byte(`{"id":"job","status":"succeeded"}`),
	})
}

// TestDeployAutomaticallyReconnects verifies ordinary deploy needs no manual watch command after gRPC stream interruptions.
func TestDeployAutomaticallyReconnects(t *testing.T) {
	fixture := &reconnectController{}
	path, handler := controlrpcconnect.NewControllerHandler(fixture)
	mux := http.NewServeMux()
	mux.Handle(path, handler)
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	remote := &client.Client{URL: server.URL, HTTP: server.Client(), Token: "fixture-token"}
	var stdout, stderr bytes.Buffer
	approvals := 0
	options := Options{Client: remote, Home: t.TempDir(), CWD: project(t)}
	// Exactly one explicit approval authorizes the deployment before observation begins.
	options.Prompt = func(string, bool) (string, error) { approvals++; return "yes", nil }
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := RunWithOptions(ctx, []string{"deploy"}, strings.NewReader(""), &stdout, &stderr, options)
	// The original deploy invocation must stay alive through both observation failures.
	if err != nil || !strings.Contains(stdout.String(), `"status":"succeeded"`) {
		t.Fatal("automatic observation did not reach completion", err)
	}
	// Reconnect uses reads only and preserves the original operation and approval.
	if fixture.invalid.Load() || fixture.plans.Load() != 1 || fixture.applies.Load() != 1 || approvals != 1 || fixture.streams.Load() != 3 {
		t.Fatal("reconnect changed deployment authority or lost its cursor")
	}
	assertReconnectOutput(t, stdout.String(), stderr.String())
}

// assertReconnectOutput verifies replay acknowledgement and distinct progress/result channels.
func assertReconnectOutput(t *testing.T, stdout, stderr string) {
	t.Helper()
	// Already delivered logs are suppressed while the incomplete frame is replayed once.
	if strings.Count(stderr, `"id":"job:7"`) != 1 || strings.Count(stderr, `"id":"job:8"`) != 1 {
		t.Fatal("reconnect duplicated or lost progress")
	}
	// Progress remains separate from the single authoritative terminal result.
	if strings.Count(stdout, `"status":"succeeded"`) != 1 || strings.Contains(stdout, "Provisioning") {
		t.Fatal("reconnect duplicated completion or polluted command output")
	}
}
