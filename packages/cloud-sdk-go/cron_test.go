package cloudsdk

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestSDKCronUsesRevisionBoundApprovalAndReturnsRun(t *testing.T) {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const attached = "/v1/apps/service/cron/jobs/report"
	server := newSDKServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			payload = map[string]any{"runs": []CronRun{{ID: "manual-report", Trigger: "manual", Status: "succeeded"}}}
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
	client := &Client{runner: &apiRunner{origin: server.URL, token: "test", key: private, http: server.Client()}}
	ctx := context.Background()
	status, err := client.CronStatus(ctx, "report")
	if err != nil || status.Revision != "standalone" {
		t.Fatalf("standalone status: %+v %v", status, err)
	}
	op, err := client.RunCronNow(ctx, "service/report")
	if err != nil || op.OperationID != "accepted" || op.RunID != "manual-report" {
		t.Fatalf("manual operation: %+v %v", op, err)
	}
	history, err := client.CronHistory(ctx, "service/report")
	if err != nil || len(history) != 1 || history[0].ID != op.RunID {
		t.Fatalf("history: %+v %v", history, err)
	}
	zero := 0
	if logs, err := client.CronLogs(ctx, "service/report", op.RunID, &zero); err != nil || logs != "" {
		t.Fatalf("zero log tail: %q %v", logs, err)
	}
	if _, err := client.RunCronNow(ctx, "../report"); err == nil {
		t.Fatal("accepted a malformed target")
	}
}

func TestStandaloneCronReadinessUsesScheduleStatus(t *testing.T) {
	status := ApplicationStatus{Name: "report", Status: "paused", Spec: map[string]any{"kind": "cron"}}
	if !status.Ready() {
		t.Fatal("a registered schedule should be ready even while paused")
	}
	status.CronReconcilePending = true
	if status.Ready() {
		t.Fatal("pending cron reconciliation reported readiness")
	}
}
