package controller

import (
	"context"
	"maps"
	"net/http"
	"sync"
	"testing"

	"hostlier/internal/model"
)

// functionTestRuntime extends recordingRuntime with direct function invocation recording.
type functionTestRuntime struct {
	recordingRuntime
	mu          sync.Mutex
	invokedName string
	invokedReq  model.FunctionInvokeRequest
	invokeResp  model.FunctionInvokeResponse
	invokeErr   error
}

// InvokeFunction records the invocation arguments and returns the configured test response.
func (r *functionTestRuntime) InvokeFunction(_ context.Context, name string, input model.FunctionInvokeRequest) (model.FunctionInvokeResponse, error) {
	r.mu.Lock()
	r.invokedName = name
	r.invokedReq = input
	resp, err := r.invokeResp, r.invokeErr
	resp.Headers = maps.Clone(resp.Headers)
	r.mu.Unlock()
	// Return any injected wake or transport failure.
	if err != nil {
		return model.FunctionInvokeResponse{}, err
	}
	return resp, nil
}

// TestFunctionDeployListInvokeAndSchedule exercises full kind: function controller lifecycle.
func TestFunctionDeployListInvokeAndSchedule(t *testing.T) {
	rt := &functionTestRuntime{
		invokeResp: model.FunctionInvokeResponse{
			Status:     http.StatusOK,
			Headers:    map[string]string{"Content-Type": "application/json"},
			Body:       `{"ok":true,"echo":"super-secret-fn-token"}`,
			DurationMs: 12,
		},
	}
	c := newTestController(t, t.TempDir(), rt, nil)
	defer closeController(t, c)
	// Store the gateway auth secret before planning the function.
	status, res := call(t, c, true, "PUT", "/v1/secrets/fn-tok", map[string]any{"value": "super-secret-fn-token", "requestId": "req-secret"}, "")
	// Secret creation must succeed before referencing it in auth.secret.
	if status != 200 {
		t.Fatalf("create secret failed: %d %v", status, res)
	}
	fnSpec := model.Project{
		Version:     2,
		Kind:        model.FunctionKind,
		Name:        "resize-fn",
		Source:      &model.Source{Image: "ghcr.io/example/resize:v1"},
		Endpoint:    &model.Endpoint{Exposure: "public", Port: 8080, Route: "https://app.example.com/fn/resize"},
		Auth:        &model.FunctionAuth{Mode: "bearer", Secret: "secret://fn-tok"},
		IdleTimeout: "3m",
		Schedule:    "*/15 * * * *",
	}
	deployFunctionFixture(t, c, fnSpec)
	verifyFunctionAuthAndSchedule(t, c, rt, "resize-fn")
	// Deploy a regular service alongside the function to verify GET /v1/functions filters by kind.
	deployFunctionFixture(t, c, project())
	verifyFunctionListAndInvoke(t, c, rt, "resize-fn")
}

// deployFunctionFixture plans, applies and waits for one deployment in tests.
func deployFunctionFixture(t *testing.T, c *Controller, spec model.Project) {
	t.Helper()
	status, plan := call(t, c, true, "POST", "/v1/plans", map[string]any{"spec": spec}, "")
	// Planning must succeed for valid function and service manifests.
	if status != 200 {
		t.Fatalf("plan %s failed: %d %v", spec.Name, status, plan)
	}
	status, apply := call(t, c, true, "POST", "/v1/plans/"+plan["id"].(string)+"/apply", map[string]any{
		"approved":    true,
		"fingerprint": plan["fingerprint"],
		"requestId":   "req-" + spec.Name,
	}, "")
	// Applying the reviewed plan must return an accepted operation ID.
	if status != 200 {
		t.Fatalf("apply %s failed: %d %v", spec.Name, status, apply)
	}
	wait(t, c, apply["operationId"].(string))
}

// verifyFunctionAuthAndSchedule checks pinned auth secret resolution and synthesized cron schedule.
func verifyFunctionAuthAndSchedule(t *testing.T, c *Controller, rt *functionTestRuntime, name string) {
	t.Helper()
	// Runtime Deploy must receive the decrypted gateway secret under auth/function.
	if rt.values[model.FunctionAuthSecretKey] != "super-secret-fn-token" {
		t.Fatalf("missing auth secret in DeployContext: %v", rt.values)
	}
	// ResolveFunctionAuthSecret must decrypt the pinned revision for idleGateway restarts.
	resolved, err := c.ResolveFunctionAuthSecret(name)
	// Restart secret lookup must match the deployed secret value.
	if err != nil || resolved != "super-secret-fn-token" {
		t.Fatalf("ResolveFunctionAuthSecret: %q %v", resolved, err)
	}
	// Scheduled functions must register an HTTP cron entry in the unified workflow scheduler.
	schedule, err := c.store.GetWorkflowSchedule(name + "/schedule")
	// Verify the synthesized HTTP cron schedule target and bearer placeholder header.
	if err != nil || schedule.HTTP == nil || schedule.HTTP.Method != http.MethodPost || schedule.HTTP.Headers["Authorization"] != "Bearer ${HOSTLIER_FUNCTION_AUTH_SECRET}" {
		t.Fatalf("unexpected function schedule: %+v err=%v", schedule, err)
	}
}

// verifyFunctionListAndInvoke checks GET /v1/functions filtering and POST /v1/functions/{name}/invoke.
func verifyFunctionListAndInvoke(t *testing.T, c *Controller, rt *functionTestRuntime, name string) {
	t.Helper()
	status, listed := call(t, c, true, "GET", "/v1/functions", nil, "")
	// Listing must succeed and return only kind: function apps.
	if status != 200 {
		t.Fatalf("list functions failed: %d %v", status, listed)
	}
	items := listed["functions"].([]any)
	// Regular services must be excluded from GET /v1/functions.
	if len(items) != 1 || items[0].(map[string]any)["name"] != name || items[0].(map[string]any)["authMode"] != "bearer" {
		t.Fatalf("unexpected functions list: %v", items)
	}
	verifyFunctionInvokeEndpoint(t, c, rt, name)
}

// verifyFunctionInvokeEndpoint tests happy-path invoke redaction and error rejection.
func verifyFunctionInvokeEndpoint(t *testing.T, c *Controller, rt *functionTestRuntime, name string) {
	t.Helper()
	status, invoked := call(t, c, true, "POST", "/v1/functions/"+name+"/invoke", map[string]any{
		"method": "POST",
		"path":   "/run",
		"body":   `{"width":800}`,
	}, "")
	// Invoke must forward payload, wake runtime and redact leaked controller secrets from response body.
	if status != 200 || rt.invokedName != name || rt.invokedReq.Path != "/run" || invoked["body"] != `{"ok":true,"echo":"[REDACTED]"}` {
		t.Fatalf("unexpected invoke result: status=%d res=%v req=%+v", status, invoked, rt.invokedReq)
	}
	// Invoking an ordinary service via /v1/functions/{name}/invoke must return 404.
	status, _ = call(t, c, true, "POST", "/v1/functions/demo/invoke", map[string]any{}, "")
	// Non-function apps are hidden from the functions invoke endpoint.
	if status != 404 {
		t.Fatalf("expected 404 for non-function app, got %d", status)
	}
	// Invalid HTTP method on invoke must fail with 400.
	status, _ = call(t, c, true, "POST", "/v1/functions/"+name+"/invoke", map[string]any{"method": "TRACE"}, "")
	// Unsupported HTTP verbs must be rejected before touching the runtime.
	if status != 400 {
		t.Fatalf("expected 400 for invalid invoke method, got %d", status)
	}
	verifyConcurrentStatelessInvokes(t, c, name)
}

// verifyConcurrentStatelessInvokes confirms concurrent function invokes redact secrets without mutating state events.
func verifyConcurrentStatelessInvokes(t *testing.T, c *Controller, name string) {
	t.Helper()
	eventsBefore := len(c.state.Events)
	var wg sync.WaitGroup
	// Issue concurrent invocations to exercise out-of-lock redaction and stateless POST dispatch.
	for range 8 {
		wg.Add(1)
		// Run each concurrent invocation in its own goroutine under the race detector.
		go func() {
			defer wg.Done()
			st, out := call(t, c, true, "POST", "/v1/functions/"+name+"/invoke", map[string]any{"method": "POST", "body": `{}`}, "")
			// Every concurrent invocation must succeed and redact secrets cleanly.
			if st != 200 || out["body"] != `{"ok":true,"echo":"[REDACTED]"}` {
				t.Errorf("concurrent invoke failed: status=%d out=%v", st, out)
			}
		}()
	}
	wg.Wait()
	// Stateless invokes must not append audit events to persisted aggregate state.
	if len(c.state.Events) != eventsBefore {
		t.Fatalf("stateless invokes mutated controller events: before=%d after=%d", eventsBefore, len(c.state.Events))
	}
}
