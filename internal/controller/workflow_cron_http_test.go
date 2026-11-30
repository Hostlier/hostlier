package controller

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hostlier/internal/model"
	"hostlier/internal/workflowrun"
)

func TestHTTPCronAndContainerCronCreateDurableWorkflowsUnderTheHood(t *testing.T) {
	var mu sync.Mutex
	var gotAuth, gotBody, gotMethod string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		gotBody = string(body)
		gotMethod = r.Method
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"synced":true}`))
	}))
	defer server.Close()

	// Verify SSRF guard blocks private/loopback/metadata IPs while allowing public IPs.
	for _, blocked := range []string{"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1", "169.254.169.254", "::1", "fe80::1", "fc00::1"} {
		if publicRoutableIP(netip.MustParseAddr(blocked)) {
			t.Fatalf("expected non-public IP %s to be blocked", blocked)
		}
	}
	if !publicRoutableIP(netip.MustParseAddr("93.184.216.34")) {
		t.Fatal("expected public IP to be allowed")
	}

	var nowUnix atomic.Int64
	nowUnix.Store(time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC).UnixMilli())
	clock := func() time.Time { return time.UnixMilli(nowUnix.Load()).UTC() }
	rt := &cronTestRuntime{}
	c := newTestController(t, t.TempDir(), rt, clock)
	c.opts.CronHTTPClient = server.Client()
	defer closeController(t, c)

	request := func(method, path string, body any, want int) map[string]any {
		t.Helper()
		status, result := call(t, c, true, method, path, body, "")
		if status != want {
			t.Fatalf("%s %s returned %d, want %d: %v", method, path, status, want, result)
		}
		return result
	}
	apply := func(plan map[string]any) {
		t.Helper()
		accepted := request("POST", "/v1/plans/"+plan["id"].(string)+"/apply", map[string]any{
			"fingerprint": plan["fingerprint"], "approved": true, "requestId": plan["id"],
		}, 200)
		op := wait(t, c, accepted["operationId"].(string))
		if op["status"] != "succeeded" {
			t.Fatalf("operation failed: %+v", op)
		}
	}

	// Store a secret referenced via ${API_TOKEN} in HTTP cron header.
	request("PUT", "/v1/secrets/api-token", map[string]any{"value": "top-secret-token", "requestId": "create-api-token"}, 200)

	// 1. Deploy a standalone HTTP cron — zero container image, zero Go workflow binary required!
	httpCron := model.Project{
		Version:  2,
		Kind:     model.CronKind,
		Name:     "ping-api",
		Schedule: "0 * * * *",
		TimeZone: "Etc/UTC",
		HTTP: &model.CronHTTP{
			Method: "POST",
			URL:    server.URL + "/sync",
			Headers: map[string]string{
				"Content-Type":  "application/json",
				"Authorization": "Bearer ${API_TOKEN}",
			},
			Body:           `{"source":"cron"}`,
			TimeoutSeconds: 15,
		},
		Secrets: map[string]string{"API_TOKEN": "api-token"},
	}
	plan := request("POST", "/v1/plans", map[string]any{"spec": httpCron}, 200)
	apply(plan)

	status := request("GET", "/v1/apps/ping-api/cron", nil, 200)
	if status["status"] != "scheduled" || status["http"].(map[string]any)["method"] != "POST" {
		t.Fatalf("unexpected HTTP cron status: %+v", status)
	}

	// Trigger a scheduled tick at 11:00 UTC.
	due := time.Date(2026, 11, 30, 11, 0, 1, 0, time.UTC)
	nowUnix.Store(due.UnixMilli())
	c.tickWorkflowCrons(due)

	var runID string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		runs := request("GET", "/v1/apps/ping-api/cron/runs", nil, 200)["runs"].([]any)
		if len(runs) == 1 {
			first := runs[0].(map[string]any)
			runID = first["id"].(string)
			if first["status"] == "succeeded" {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if runID == "" {
		t.Fatal("HTTP cron did not launch a durable workflow run")
	}
	mu.Lock()
	if gotMethod != "POST" || gotAuth != "Bearer top-secret-token" || gotBody != `{"source":"cron"}` {
		t.Fatalf("unexpected HTTP request delivered: method=%q auth=%q body=%q", gotMethod, gotAuth, gotBody)
	}
	mu.Unlock()

	// Verify durable workflow run & history exist (and never leak the secret value!).
	wfRun, err := c.store.GetWorkflowRun(runID)
	if err != nil || wfRun.ExecutionKind() != workflowrun.CronHTTPKind || wfRun.Status != "succeeded" {
		t.Fatalf("expected succeeded cron-http workflow run, got %+v %v", wfRun, err)
	}
	logs := request("GET", "/v1/apps/ping-api/cron/runs/"+runID+"/logs", nil, 200)["text"].(string)
	if !strings.Contains(logs, "HTTP POST") || !strings.Contains(logs, "-> 200") || strings.Contains(logs, "top-secret-token") {
		t.Fatalf("unexpected HTTP cron logs: %q", logs)
	}

	// 2. Deploy a container cron and confirm its runs are automatically mirrored as durable workflow runs!
	containerCron := model.Project{
		Version:  2,
		Kind:     model.CronKind,
		Name:     "nightly-report",
		Schedule: "@daily",
		Source:   &model.Source{Image: "example/report:1"},
	}
	cPlan := request("POST", "/v1/plans", map[string]any{"spec": containerCron}, 200)
	apply(cPlan)
	// Reading cron history automatically mirrors K3s runs into durable workflow_runs.
	_ = request("GET", "/v1/apps/nightly-report/cron/runs", nil, 200)
	allWorkflowRuns, err := c.store.WorkflowRuns("", false, 100)
	if err != nil {
		t.Fatal(err)
	}
	var sawHTTP, sawContainer bool
	for _, r := range allWorkflowRuns {
		if r.ExecutionKind() == workflowrun.CronHTTPKind && r.Application == "ping-api" {
			sawHTTP = true
		}
		if r.ExecutionKind() == workflowrun.CronContainerKind && r.Application == "nightly-report" && r.Status == "succeeded" {
			sawContainer = true
		}
	}
	if !sawHTTP || !sawContainer {
		t.Fatalf("expected both HTTP and container crons in durable workflow_runs: http=%v container=%v", sawHTTP, sawContainer)
	}
}
