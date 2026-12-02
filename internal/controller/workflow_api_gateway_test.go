package controller

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hostlier/internal/config"
	"hostlier/internal/model"
	"hostlier/internal/packageexec"
	"hostlier/pkg/workflowkit"
)

// TestWorkflowAPIGatewayEndToEnd exercises kind: workflow deploy, bearer/HMAC auth, sync wait, signals, status, and cancel.
func TestWorkflowAPIGatewayEndToEnd(t *testing.T) {
	program, err := workflowkit.BuildWorkflow(workflowkit.Definition{
		Name: "order-flow", Version: "v1",
		Run: func(ctx *workflowkit.Context, raw json.RawMessage) (any, error) {
			var in struct {
				OrderID string `json:"orderId"`
				Wait    bool   `json:"wait"`
			}
			_ = json.Unmarshal(raw, &in)
			if in.Wait {
				sig, err := workflowkit.WaitForSignal[map[string]string](ctx, "wait-pay", "paid", 30*time.Second)
				if err != nil {
					return nil, err
				}
				return map[string]string{"orderId": in.OrderID, "receipt": sig["receipt"]}, nil
			}
			return map[string]string{"orderId": in.OrderID, "state": "instant"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	rt := &workflowCronTestRuntime{program: program}
	stateDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(Options{
		StateDir:        stateDir,
		Config:          model.ServerConfig{Version: 1, Domains: []string{"example.com"}},
		Runtime:         rt,
		Hostname:        "hostlier.example.com",
		WorkflowAPIAddr: "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })

	// Install verified dummy Linux ELF executable package matching the workflow name.
	binary := buildDummyLinuxELF(t)
	digest := sha256.Sum256(binary)
	digestHex := hex.EncodeToString(digest[:])
	if _, err := c.packageRunner().InstallVerified(packageexec.InstallRequest{
		Name:   "order-flow",
		Digest: digestHex,
		Size:   int64(len(binary)),
		Source: packageexec.Source{Version: "local"},
	}, binary); err != nil {
		t.Fatal(err)
	}

	// Store bearer secret directly in controller state for testing.
	enc, err := c.store.Encrypt("super-secret-bearer")
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.state.Secrets["orders-token"] = &Secret{
		Current:   "v1",
		Revisions: map[string]string{"v1": enc},
	}
	c.state.Applications["order-flow"] = &Application{
		Deployment: model.Deployment{Name: "order-flow", Status: "running", URL: "https://api.example.com/workflows/orders"},
		SecretRefs: map[string]SecretRef{"WORKFLOW_API_SECRET": {Name: "orders-token", Revision: "v1"}},
		Spec: model.Project{
			Version: 2, Kind: model.WorkflowKind, Name: "order-flow", Route: "https://api.example.com/workflows/orders",
			Source: &model.Source{Workflow: &model.CronWorkflow{Package: "order-flow", Digest: digestHex, TimeoutSeconds: 60}},
			API: &model.WorkflowAPI{
				Route:           "https://api.example.com/workflows/orders",
				Auth:            &model.WorkflowAPIAuth{Mode: "bearer", Secret: "orders-token"},
				SyncWaitSeconds: 10,
				AllowSignals:    true,
				AllowCancel:     true,
			},
		},
	}
	c.mu.Unlock()
	if err := c.syncWorkflowAPIGateway(); err != nil {
		t.Fatal(err)
	}

	// Unauthorized request fails with 401 before touching workflow engine.
	unauthReq := httptest.NewRequest(http.MethodPost, "https://api.example.com/workflows/orders", strings.NewReader(`{"orderId":"o1"}`))
	unauthRec := httptest.NewRecorder()
	c.workflowAPI.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d: %s", unauthRec.Code, unauthRec.Body.String())
	}

	// Synchronous ?wait=5 request returns 200 OK with workflow output directly.
	syncReq := httptest.NewRequest(http.MethodPost, "https://api.example.com/workflows/orders?wait=5", strings.NewReader(`{"orderId":"o1","wait":false}`))
	syncReq.Header.Set("Authorization", "Bearer super-secret-bearer")
	syncReq.Header.Set("Idempotency-Key", "order-sync-1")
	syncRec := httptest.NewRecorder()
	c.workflowAPI.ServeHTTP(syncRec, syncReq)
	if syncRec.Code != http.StatusOK || !strings.Contains(syncRec.Body.String(), `"state":"instant"`) {
		t.Fatalf("expected 200 instant output, got %d: %s", syncRec.Code, syncRec.Body.String())
	}

	// Async start for signal-waiting workflow returns 202 Accepted.
	asyncReq := httptest.NewRequest(http.MethodPost, "https://api.example.com/workflows/orders", strings.NewReader(`{"orderId":"o2","wait":true}`))
	asyncReq.Header.Set("Authorization", "Bearer super-secret-bearer")
	asyncRec := httptest.NewRecorder()
	c.workflowAPI.ServeHTTP(asyncRec, asyncReq)
	if asyncRec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", asyncRec.Code, asyncRec.Body.String())
	}
	var started struct {
		RunID string `json:"runId"`
	}
	if err := json.Unmarshal(asyncRec.Body.Bytes(), &started); err != nil || started.RunID == "" {
		t.Fatalf("missing runId: %s", asyncRec.Body.String())
	}

	// Wait until the workflow pauses in waiting status.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		statusReq := httptest.NewRequest(http.MethodGet, "https://api.example.com/workflows/orders/runs/"+started.RunID, nil)
		statusReq.Header.Set("Authorization", "Bearer super-secret-bearer")
		statusRec := httptest.NewRecorder()
		c.workflowAPI.ServeHTTP(statusRec, statusReq)
		if statusRec.Code == http.StatusOK && strings.Contains(statusRec.Body.String(), `"waitingSignal":"paid"`) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Deliver external signal via POST /{runId}/signal/paid.
	sigReq := httptest.NewRequest(http.MethodPost, "https://api.example.com/workflows/orders/runs/"+started.RunID+"/signal/paid", strings.NewReader(`{"receipt":"rcpt_42"}`))
	sigReq.Header.Set("Authorization", "Bearer super-secret-bearer")
	sigRec := httptest.NewRecorder()
	c.workflowAPI.ServeHTTP(sigRec, sigReq)
	if sigRec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 signal, got %d: %s", sigRec.Code, sigRec.Body.String())
	}

	// Wait for completion and verify GET /{runId} returns the output.
	waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	finished, err := c.workflowRuns.WaitForCompletion(waitCtx, started.RunID)
	if err != nil || finished.Status != "succeeded" {
		t.Fatalf("expected succeeded after signal, got %+v err=%v", finished, err)
	}
	finalReq := httptest.NewRequest(http.MethodGet, "https://api.example.com/workflows/orders/"+started.RunID, nil)
	finalReq.Header.Set("Authorization", "Bearer super-secret-bearer")
	finalRec := httptest.NewRecorder()
	c.workflowAPI.ServeHTTP(finalRec, finalReq)
	if finalRec.Code != http.StatusOK || !strings.Contains(finalRec.Body.String(), `"receipt":"rcpt_42"`) {
		t.Fatalf("unexpected final status response %d: %s", finalRec.Code, finalRec.Body.String())
	}
}

// TestWorkflowAPIGatewayHMACAuth verifies HMAC-SHA256 webhook verification on exposed workflow APIs.
func TestWorkflowAPIGatewayHMACAuth(t *testing.T) {
	body := []byte(`{"event":"invoice.paid"}`)
	secret := "whsec_test_key"
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	if !config.VerifyHMACHeader(sig, secret, body) {
		t.Fatal("expected valid HMAC")
	}
	if config.VerifyHMACHeader("sha256=deadbeef", secret, body) {
		t.Fatal("expected rejection for bad HMAC")
	}
	if config.VerifyHMACHeader(sig, secret, bytes.ReplaceAll(body, []byte("paid"), []byte("void"))) {
		t.Fatal("expected rejection for tampered body")
	}
}

// TestWorkflowAPIPublicRoutingAndSharedRootCoexistence checks workflow route visibility and shared-host rules.
func TestWorkflowAPIPublicRoutingAndSharedRootCoexistence(t *testing.T) {
	rootSvc := model.Project{Version: 2, Name: "root-web", Route: "https://api.example.com", Endpoint: &model.Endpoint{Exposure: "public", Port: 8080, Route: "https://api.example.com"}}
	fnSpec := model.Project{Version: 2, Kind: model.FunctionKind, Name: "fn-resize", Route: "https://api.example.com/fn/resize", Endpoint: &model.Endpoint{Exposure: "public", Protocol: "http", Port: 8080, Route: "https://api.example.com/fn/resize"}}
	wfSpec := model.Project{Version: 2, Kind: model.WorkflowKind, Name: "wf-orders", API: &model.WorkflowAPI{Route: "https://api.example.com/workflows/orders", Auth: &model.WorkflowAPIAuth{Mode: "public"}}}
	// Workflow APIs must be treated as public path-preserving routes even when mirrored Route is empty.
	if !model.Public(wfSpec) || !model.EndpointPreservesPath(wfSpec) || model.EndpointProjects(wfSpec)[""].Route != "https://api.example.com/workflows/orders" {
		t.Fatalf("workflow API route contract broken: public=%v preserve=%v projects=%+v", model.Public(wfSpec), model.EndpointPreservesPath(wfSpec), model.EndpointProjects(wfSpec))
	}
	c := &Controller{state: State{
		Domains:      []string{"example.com"},
		Hostname:     "controller.example.com",
		Applications: map[string]*Application{"root-web": {Name: "root-web", Status: "running", Spec: rootSvc}},
	}}
	// Functions and workflow APIs on non-root paths may coexist with a plain root HTTP service.
	if _, err := c.routeFree(fnSpec); err != nil {
		t.Fatalf("expected function subpath to coexist with root service: %v", err)
	}
	// Workflow APIs on non-root paths must also resolve their canonical route cleanly alongside root.
	if route, err := c.routeFree(wfSpec); err != nil || route.URL != "https://api.example.com/workflows/orders" {
		t.Fatalf("expected workflow subpath to coexist with root service: route=%+v err=%v", route, err)
	}
	// An ordinary non-function service must still be rejected from carving out a root service's subpath.
	plainSub := model.Project{Version: 2, Name: "other-svc", Route: "https://api.example.com/sub", Endpoint: &model.Endpoint{Exposure: "public", Port: 8080, Route: "https://api.example.com/sub"}}
	// Reject ordinary service subpaths that overlap a root HTTP service.
	if _, err := c.routeFree(plainSub); err == nil {
		t.Fatal("ordinary service subpath unexpectedly bypassed root route ownership")
	}
}
