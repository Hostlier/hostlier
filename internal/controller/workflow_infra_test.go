package controller

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"hostlier/internal/model"
	"hostlier/internal/workflowrun"
)

type infraActionRuntime struct {
	recordingRuntime
	mu2           sync.Mutex
	runtimeName   string
	deploys       []model.Project
	actions       []string
	actionHasPrev bool
}

func (r *infraActionRuntime) Name() string {
	if r.runtimeName != "" {
		return r.runtimeName
	}
	return "k3s"
}

func (r *infraActionRuntime) Deploy(ctx context.Context, p model.Project, c model.DeployContext) (model.Deployment, error) {
	dep, err := r.recordingRuntime.Deploy(ctx, p, c)
	if err == nil {
		r.mu2.Lock()
		r.deploys = append(r.deploys, p)
		r.mu2.Unlock()
	}
	return dep, err
}

func (r *infraActionRuntime) Action(_ context.Context, name, action string, ctx model.ActionContext) error {
	r.mu2.Lock()
	defer r.mu2.Unlock()
	r.actions = append(r.actions, name+":"+action)
	if ctx.Application != nil && ctx.Application.RuntimeID != "" {
		r.actionHasPrev = true
	}
	return nil
}

func TestWorkflowInfraScopeAuthorityAndRealOperations(t *testing.T) {
	rt := &infraActionRuntime{runtimeName: "k3s"}
	c := newTestController(t, t.TempDir(), rt, time.Now)
	defer closeController(t, c)

	one := 1
	spec := model.Project{
		Version:   1,
		Name:      "api",
		Image:     "example/api@sha256:" + strings.Repeat("a", 64),
		Port:      8080,
		Health:    &model.Health{Path: "/health"},
		Route:     "https://api.example.test",
		Replicas:  &one,
		Resources: &model.Limits{CPU: "0.5", Memory: "256Mi"},
	}
	c.mu.Lock()
	c.state.Applications["api"] = &Application{
		Deployment: model.Deployment{Name: "api", Status: "running", RuntimeID: "rt-api-1", URL: spec.Route, ImageDigest: spec.Image},
		Spec:       spec,
		SecretRefs: map[string]SecretRef{},
		Revision:   "rev-1",
	}
	c.state.Applications["other"] = &Application{
		Deployment: model.Deployment{Name: "other", Status: "running", RuntimeID: "rt-other-1", URL: "https://other.example.test", ImageDigest: spec.Image},
		Spec:       model.Project{Name: "other", Image: spec.Image, Port: 8080, Route: "https://other.example.test", Replicas: &one, Resources: &model.Limits{CPU: "0.5", Memory: "256Mi"}},
		SecretRefs: map[string]SecretRef{},
	}
	c.mu.Unlock()

	exec := &controllerInfraExecutor{c: c}

	// 1. Default-deny: even an unrestricted owner ("local") cannot call ANY infra op without declared InfraScope.
	unscopedRun := workflowrun.Run{
		ID:    strings.Repeat("a", 64),
		Owner: "local",
		Request: workflowrun.Start{
			RequestID: "req-unscoped",
			Package:   "maint",
			Digest:    strings.Repeat("b", 64),
			Input:     json.RawMessage(`{}`),
		},
	}
	for _, tc := range []struct {
		op     string
		target string
		params map[string]any
	}{
		{"app-status", "api", nil},
		{"app-action", "api", map[string]any{"action": "restart"}},
		{"scale-app", "api", map[string]any{"replicas": float64(3)}},
	} {
		if _, err := exec.ExecuteInfraOp(context.Background(), unscopedRun, tc.op, tc.target, tc.params); err == nil {
			t.Fatalf("default-deny failed: unscoped run was allowed to call %s on %s", tc.op, tc.target)
		}
	}

	// 2. Scoped run: allows declared ops on "api", denies undeclared target "other" and undeclared op "backup-volume".
	scopedRun := unscopedRun
	scopedRun.Request.Infra = &workflowrun.InfraScope{
		Operations: []string{"app-status", "app-action", "scale-app"},
		Apps:       []string{"api"},
	}
	if _, err := exec.ExecuteInfraOp(context.Background(), scopedRun, "app-action", "other", map[string]any{"action": "restart"}); err == nil {
		t.Fatal("target outside InfraScope.Apps must be denied")
	}
	if _, err := exec.ExecuteInfraOp(context.Background(), scopedRun, "backup-volume", "api", map[string]any{"volume": "data"}); err == nil {
		t.Fatal("operation outside InfraScope.Operations must be denied")
	}

	// 3. app-action runs through queueAppAction -> real Operation -> Runtime.Action with ActionContext.Application!
	rawAct, err := exec.ExecuteInfraOp(context.Background(), scopedRun, "app-action", "api", map[string]any{"action": "restart"})
	if err != nil {
		t.Fatalf("approved app-action failed: %v", err)
	}
	var actOut map[string]any
	if err := json.Unmarshal(rawAct, &actOut); err != nil {
		t.Fatal(err)
	}
	actOpID, _ := actOut["operationId"].(string)
	if actOpID == "" {
		t.Fatalf("app-action must return audited operationId, got %s", string(rawAct))
	}
	c.mu.Lock()
	actOp := c.state.Operations[actOpID]
	c.mu.Unlock()
	if actOp == nil || actOp.Kind != "action" || actOp.Action != "restart" || actOp.Status != "succeeded" {
		t.Fatalf("expected completed action operation, got %+v", actOp)
	}
	rt.mu2.Lock()
	hasPrev := rt.actionHasPrev
	actions := append([]string(nil), rt.actions...)
	rt.mu2.Unlock()
	if !hasPrev || len(actions) != 1 || actions[0] != "api:restart" {
		t.Fatalf("expected Runtime.Action with previous Deployment, got hasPrev=%v actions=%v", hasPrev, actions)
	}

	// 4. scale-app with replicas > 0 runs through real deploy Operation -> Runtime.Deploy with replicas=3!
	rawScale, err := exec.ExecuteInfraOp(context.Background(), scopedRun, "scale-app", "api", map[string]any{"replicas": float64(3)})
	if err != nil {
		t.Fatalf("approved scale-app failed: %v", err)
	}
	var scaleOut map[string]any
	if err := json.Unmarshal(rawScale, &scaleOut); err != nil {
		t.Fatal(err)
	}
	scaleOpID, _ := scaleOut["operationId"].(string)
	if scaleOpID == "" {
		t.Fatalf("scale-app must return audited operationId, got %s", string(rawScale))
	}
	c.mu.Lock()
	scaleOp := c.state.Operations[scaleOpID]
	updatedApp := c.state.Applications["api"]
	c.mu.Unlock()
	if scaleOp == nil || scaleOp.Kind != "deploy" || scaleOp.Status != "succeeded" {
		t.Fatalf("expected completed deploy operation for scale-app, got %+v", scaleOp)
	}
	if updatedApp == nil || model.DesiredReplicas(updatedApp.Spec) != 3 {
		t.Fatalf("expected app scaled to 3 replicas, got %+v", updatedApp)
	}
	rt.mu2.Lock()
	deploys := append([]model.Project(nil), rt.deploys...)
	rt.mu2.Unlock()
	if len(deploys) != 1 || model.DesiredReplicas(deploys[0]) != 3 {
		t.Fatalf("expected Runtime.Deploy invoked with replicas=3, got %+v", deploys)
	}

	// 5. humanWorkflowReview exposes InfraScope clearly before approval.
	startBody, _ := json.Marshal(scopedRun.Request)
	reviewRaw, err := c.humanWorkflowReview(humanRequest{Method: "POST", Path: "/v1/workflow-runs", Body: startBody}, map[string]any{})
	if err != nil {
		t.Fatalf("humanWorkflowReview failed: %v", err)
	}
	if !strings.Contains(string(reviewRaw), `"infraScope"`) || !strings.Contains(string(reviewRaw), `"scale-app"`) {
		t.Fatalf("humanWorkflowReview must surface infraScope, got %s", string(reviewRaw))
	}

	// 6. Action grant check: a workflows.run-only grant cannot self-approve a workflow requesting infra mutations.
	wfOnlyGrant := &Authorization{
		ID:      "g-wf-only",
		Device:  "bot",
		Host:    "local",
		Scope:   "actions",
		Actions: []string{model.WorkflowsRun},
	}
	if c.grantAllowsWorkflowStart(wfOnlyGrant, startBody) {
		t.Fatal("workflows.run-only grant must not self-approve workflow infra mutations")
	}
	fullGrant := &Authorization{
		ID:      "g-full",
		Device:  "bot",
		Host:    "local",
		Scope:   "actions",
		Actions: []string{model.WorkflowsRun, model.AppsRead, model.AppsStart, model.AppsStop, model.AppsRestart, model.AppsScale},
		Apps:    []string{"api"},
	}
	if !c.grantAllowsWorkflowStart(fullGrant, startBody) {
		t.Fatal("grant covering all declared workflow infra actions and apps should be allowed")
	}
}
