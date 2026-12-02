package cron

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"connectrpc.com/connect"
	pb "hostlier/internal/controlrpc"
	"hostlier/internal/controlrpc/controlrpcconnect"
	"hostlier/packages/cloud-sdk-go/internal/transport"
)

type cronRPCFixture struct {
	controlrpcconnect.UnimplementedControllerHandler
	api http.Handler
}

func newCronTestServer(t *testing.T, api http.Handler) *httptest.Server {
	t.Helper()
	_, handler := controlrpcconnect.NewControllerHandler(cronRPCFixture{api: api})
	server := httptest.NewUnstartedServer(handler)
	server.EnableHTTP2 = true
	server.StartTLS()
	return server
}

func (f cronRPCFixture) reply(method, path string, headers http.Header, body []byte) ([]byte, error) {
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

func (f cronRPCFixture) Command(ctx context.Context, in *connect.Request[pb.CommandRequest]) (*connect.Response[pb.CommandReply], error) {
	data, err := f.reply(in.Msg.Method, in.Msg.Route, in.Header(), in.Msg.JsonBody)
	return connect.NewResponse(&pb.CommandReply{JsonBody: data}), err
}

func (f cronRPCFixture) WatchOperation(ctx context.Context, in *connect.Request[pb.EventRequest], out *connect.ServerStream[pb.Event]) error {
	data, err := f.reply("GET", "/v1/operations/"+in.Msg.OperationId+"/events", in.Header(), nil)
	if err != nil {
		return err
	}
	return out.Send(&pb.Event{Kind: "operation", JsonData: data})
}

func (f cronRPCFixture) WatchJob(ctx context.Context, in *connect.Request[pb.JobRequest], out *connect.ServerStream[pb.Event]) error {
	data, err := f.reply("GET", in.Msg.Route, in.Header(), nil)
	if err != nil {
		return err
	}
	return out.Send(&pb.Event{Kind: "receipt", JsonData: data})
}

func TestSDKCronUsesRevisionBoundApprovalAndReturnsRun(t *testing.T) {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const attached = "/v1/apps/service/cron/jobs/report"
	server := newCronTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/email/session" {
			json.NewEncoder(w).Encode(map[string]string{"epoch": strings.Repeat("a", 64)})
			return
		}
		if r.Header.Get("Authorization") != "Bearer test" || r.Header.Get("X-Hostlier-Signature") == "" {
			t.Error("cron request lost device authentication")
		}
		var payload any
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /v1/apps/report/cron":
			payload = map[string]string{"name": "report", "status": "scheduled", "revision": "standalone"}
		case "GET " + attached:
			payload = map[string]string{"name": "service/report", "status": "paused", "revision": "attached"}
		case "GET " + attached + "/runs":
			payload = map[string]any{"runs": []Run{{ID: "manual-report", Trigger: "manual", Status: "succeeded"}}}
		case "GET " + attached + "/runs/manual-report/logs?tail=0":
			payload = map[string]string{"text": ""}
		case "POST /v1/approvals":
			var request struct {
				Path, Method string
				Body         map[string]string
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Path != attached+"/action" || request.Method != "POST" || request.Body["revision"] != "attached" || request.Body["action"] != "run" {
				t.Errorf("incorrect approval: %+v, %v", request, err)
			}
			payload = map[string]string{"id": "review", "status": "approved"}
		case "POST /v1/approvals/review/execute":
			payload = map[string]string{"operationId": "accepted"}
		case "GET /v1/operations/accepted/events":
			payload = map[string]string{"id": "accepted", "status": "succeeded", "runId": "manual-report"}
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.RequestURI())
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(payload)
	}))
	defer server.Close()
	client := &Client{api: transport.NewDirect(server.URL, "test", private, server.Client())}
	ctx := context.Background()
	status, err := client.Status(ctx, "report")
	if err != nil || status.Revision != "standalone" {
		t.Fatalf("standalone status: %+v %v", status, err)
	}
	op, err := client.RunNow(ctx, "service/report")
	if err != nil || op.OperationID != "accepted" || op.RunID != "manual-report" {
		t.Fatalf("manual operation: %+v %v", op, err)
	}
	history, err := client.History(ctx, "service/report")
	if err != nil || len(history) != 1 || history[0].ID != op.RunID {
		t.Fatalf("history: %+v %v", history, err)
	}
	zero := 0
	if logs, err := client.Logs(ctx, "service/report", op.RunID, &zero); err != nil || logs != "" {
		t.Fatalf("zero log tail: %q %v", logs, err)
	}
	if _, err := client.RunNow(ctx, "../report"); err == nil {
		t.Fatal("accepted a malformed target")
	}
}
