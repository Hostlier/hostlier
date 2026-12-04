package localui

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"hostlier/internal/config"
	"hostlier/internal/model"
)

// workloadRemote mocks controller responses for plan, approval, package lookup, app read, and invoke.
type workloadRemote struct {
	uiRemote
	packages       []installedPackageView
	appSpec        model.Project
	lastPlanBody   map[string]any
	lastInvokeBody model.FunctionInvokeRequest
	invokeResponse model.FunctionInvokeResponse
}

// Request simulates narrow controller endpoints without performing real network calls.
func (r *workloadRemote) Request(_ context.Context, method, path string, body, result any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paths = append(r.paths, method+" "+path)
	var value any
	// Serve canned controller fixtures for each supported localui endpoint.
	switch {
	case method == "GET" && path == "/v1/packages":
		value = r.packages
	case method == "GET" && strings.HasPrefix(path, "/v1/apps/"):
		value = deployedAppSpecView{Name: r.appSpec.Name, Spec: r.appSpec}
	case method == "POST" && path == "/v1/plans":
		r.lastPlanBody = body.(map[string]any)
		value = planReceipt{ID: "plan-1", Fingerprint: "fp-123456"}
	case method == "POST" && path == "/v1/approvals":
		r.intent = body.(map[string]any)
		value = approvalView{ID: "approval-1", Status: "pending", Code: "ABCDEF0123456789", ExpiresAt: time.Now().Add(time.Minute).UnixMilli()}
	case method == "POST" && strings.HasSuffix(path, "/invoke"):
		r.lastInvokeBody = body.(model.FunctionInvokeRequest)
		value = r.invokeResponse
	default:
		value = map[string]any{"ok": true}
	}
	data, _ := json.Marshal(value)
	return json.Unmarshal(data, result)
}

// newWorkloadTestServer creates a localui test server backed by workloadRemote.
func newWorkloadTestServer(t *testing.T, remote *workloadRemote) *Server {
	t.Helper()
	server, err := New(remote, "http://127.0.0.1:7777")
	// Random session creation must succeed before exercising local routes.
	if err != nil {
		t.Fatal(err)
	}
	return server
}

// TestWorkloadRegisterRunSignalAndInvoke verifies workflow registration, run/signal, function registration/invoke, and resource editing.
func TestWorkloadRegisterRunSignalAndInvoke(t *testing.T) {
	remote := &workloadRemote{
		packages: []installedPackageView{{Name: "order-flow", Digest: "sha256:" + strings.Repeat("a", 64)}},
		appSpec: model.Project{
			Version:   1,
			Name:      "web-api",
			Route:     "https://api.example.com",
			Image:     "ghcr.io/acme/api@sha256:" + strings.Repeat("b", 64),
			Port:      8080,
			Resources: &model.Limits{CPU: "0.5", Memory: "256Mi"},
			Requests:  &model.Limits{CPU: "0.25", Memory: "128Mi"},
			Autoscaling: &model.Autoscaling{
				MinReplicas:      1,
				MaxReplicas:      4,
				CPUTargetPercent: 75,
			},
		},
		invokeResponse: model.FunctionInvokeResponse{Status: 200, DurationMs: 12, Body: `{"ok":true}`},
	}
	s := newWorkloadTestServer(t, remote)

	// 1. Register a kind: workflow with schedule + exposed API inside a target swarm.
	w := uiCall(s, "POST", "/api/workflows/register", `{"name":"orders","swarm":"production","package":"order-flow","schedule":"0 2 * * *","timeZone":"Etc/UTC","apiRoute":"https://api.example.com/orders","authMode":"bearer","authSecret":"order-token","syncWaitSeconds":15,"allowSignals":true,"cpu":"0.5","memory":"256Mi"}`, s.token, s.origin)
	if w.Code != http.StatusOK {
		t.Fatalf("workflow register failed: %d %s", w.Code, w.Body.String())
	}
	if spec, ok := remote.lastPlanBody["spec"].(model.Project); !ok || spec.Swarm != "production" {
		t.Fatalf("expected workflow swarm=production in plan spec, got %#v", remote.lastPlanBody["spec"])
	}
	if remote.intent["path"] != "/v1/plans/plan-1/apply" {
		t.Fatalf("expected plan apply approval, got %#v", remote.intent)
	}

	// 2. Start a durable workflow run with automatic digest resolution.
	w = uiCall(s, "POST", "/api/workflows/run", `{"package":"order-flow","input":{"orderId":"o-1"}}`, s.token, s.origin)
	if w.Code != http.StatusOK {
		t.Fatalf("workflow run failed: %d %s", w.Code, w.Body.String())
	}
	if remote.intent["path"] != "/v1/workflow-runs" {
		t.Fatalf("expected workflow-runs approval, got %#v", remote.intent)
	}

	// 3. Deliver a durable signal and cancel via approval proposals.
	w = uiCall(s, "POST", "/api/workflows/run-42/signal", `{"signal":"approve","payload":{"ok":true}}`, s.token, s.origin)
	if w.Code != http.StatusOK || remote.intent["path"] != "/v1/workflow-runs/run-42/signal/approve" {
		t.Fatalf("workflow signal failed: %d %s %#v", w.Code, w.Body.String(), remote.intent)
	}
	w = uiCall(s, "POST", "/api/workflows/run-42/cancel", `{}`, s.token, s.origin)
	if w.Code != http.StatusOK || remote.intent["path"] != "/v1/workflow-runs/run-42/cancel" {
		t.Fatalf("workflow cancel failed: %d %s %#v", w.Code, w.Body.String(), remote.intent)
	}

	// 4. Register a container-backed kind: function inside a swarm and invoke it directly.
	w = uiCall(s, "POST", "/api/functions/register", `{"name":"resize","swarm":"production","route":"https://fn.example.com/resize","image":"ghcr.io/acme/resize:1","port":8080,"idleTimeout":"5m","timeoutSeconds":30,"authMode":"bearer","authSecret":"fn-key","cpu":"0.5","memory":"256Mi"}`, s.token, s.origin)
	if w.Code != http.StatusOK || remote.intent["path"] != "/v1/plans/plan-1/apply" {
		t.Fatalf("function register failed: %d %s %#v", w.Code, w.Body.String(), remote.intent)
	}
	if spec, ok := remote.lastPlanBody["spec"].(model.Project); !ok || spec.Swarm != "production" {
		t.Fatalf("expected function swarm=production in plan spec, got %#v", remote.lastPlanBody["spec"])
	}
	w = uiCall(s, "POST", "/api/functions/resize/invoke", `{"method":"POST","path":"/run","body":"{\"x\":1}"}`, s.token, s.origin)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"durationMs":12`) {
		t.Fatalf("function invoke failed: %d %s", w.Code, w.Body.String())
	}

	// 5. Edit pod resources on a deployed service while preserving autoscaling when replicas is omitted.
	w = uiCall(s, "POST", "/api/deployments/web-api/resources", `{"cpu":"1","memory":"512Mi","requestCpu":"0.25","requestMemory":"128Mi"}`, s.token, s.origin)
	if w.Code != http.StatusOK {
		t.Fatalf("resource edit failed: %d %s", w.Code, w.Body.String())
	}
	plannedSpec, ok := remote.lastPlanBody["spec"].(model.Project)
	if !ok || plannedSpec.Resources == nil || plannedSpec.Resources.CPU != "1" || plannedSpec.Resources.Memory != "512Mi" {
		t.Fatalf("unexpected updated limits: %#v", plannedSpec.Resources)
	}
	if plannedSpec.Requests == nil || plannedSpec.Requests.CPU != "0.25" || plannedSpec.Requests.Memory != "128Mi" {
		t.Fatalf("unexpected updated requests: %#v", plannedSpec.Requests)
	}
	if plannedSpec.Autoscaling == nil {
		t.Fatalf("expected autoscaling to be preserved when replicas is not edited")
	}
	if remote.lastPlanBody["action"] != "scale" {
		t.Fatalf("expected scale action, got %#v", remote.lastPlanBody["action"])
	}
}

// TestResourceEditAcrossDeployedWorkloadKinds verifies round-trip resource editing on deployed workflows, functions, and rejections on non-pod kinds.
func TestResourceEditAcrossDeployedWorkloadKinds(t *testing.T) {
	// 1. Deployed kind: workflow with mirrored api.route survives pod resource edits cleanly.
	wfSpec, err := config.ValidateProject(model.Project{
		Version:   2,
		Kind:      model.WorkflowKind,
		Name:      "orders",
		Source:    &model.Source{Workflow: &model.CronWorkflow{Package: "order-flow", Digest: strings.Repeat("a", 64)}},
		API:       &model.WorkflowAPI{Route: "https://api.example.com/orders", Auth: &model.WorkflowAPIAuth{Mode: "bearer", Secret: "tok"}},
		Resources: &model.Limits{CPU: "0.5", Memory: "256Mi"},
	})
	if err != nil {
		t.Fatalf("workflow seed failed: %v", err)
	}
	remote := &workloadRemote{appSpec: wfSpec}
	s := newWorkloadTestServer(t, remote)
	w := uiCall(s, "POST", "/api/deployments/orders/resources", `{"cpu":"1","memory":"512Mi"}`, s.token, s.origin)
	if w.Code != http.StatusOK {
		t.Fatalf("workflow resource edit failed: %d %s", w.Code, w.Body.String())
	}
	w = uiCall(s, "POST", "/api/deployments/orders/resources", `{"replicas":2}`, s.token, s.origin)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected replicas rejection on workflow, got %d %s", w.Code, w.Body.String())
	}

	// 2. Deployed kind: function with Bearer auth and idleTimeout survives pod resource edits cleanly.
	fnSpec, err := config.ValidateProject(model.Project{
		Version:     2,
		Kind:        model.FunctionKind,
		Name:        "resize",
		Route:       "https://fn.example.com/resize",
		Source:      &model.Source{Image: "ghcr.io/acme/resize@sha256:" + strings.Repeat("c", 64)},
		Port:        8080,
		IdleTimeout: "5m",
		Auth:        &model.FunctionAuth{Mode: "bearer", Secret: "fn-key"},
		Resources:   &model.Limits{CPU: "0.5", Memory: "256Mi"},
	})
	if err != nil {
		t.Fatalf("function seed failed: %v", err)
	}
	remote.appSpec = fnSpec
	w = uiCall(s, "POST", "/api/deployments/resize/resources", `{"cpu":"1","memory":"512Mi"}`, s.token, s.origin)
	if w.Code != http.StatusOK {
		t.Fatalf("function resource edit failed: %d %s", w.Code, w.Body.String())
	}

	// 3. HTTP cron and memory exports reject pod resource edits cleanly.
	remote.appSpec = model.Project{Version: 2, Kind: model.CronKind, Name: "ping", Schedule: "*/5 * * * *", HTTP: &model.CronHTTP{URL: "https://example.com/ping"}}
	w = uiCall(s, "POST", "/api/deployments/ping/resources", `{"cpu":"0.5"}`, s.token, s.origin)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected HTTP cron rejection, got %d %s", w.Code, w.Body.String())
	}
	remote.appSpec = model.Project{Version: 2, Kind: "memory", Name: "vault"}
	w = uiCall(s, "POST", "/api/deployments/vault/resources", `{"cpu":"0.5"}`, s.token, s.origin)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected memory rejection, got %d %s", w.Code, w.Body.String())
	}
}
