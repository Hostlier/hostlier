package workflowkit

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// TestCommonWorkflowBuilderValidatesDeploymentGraph verifies one builder with explicit execution contracts.
func TestCommonWorkflowBuilderValidatesDeploymentGraph(t *testing.T) {
	spec := &Deployment{Steps: []DeploymentStep{{ID: "database", Package: "postgres", Config: map[string]any{"storage": "1Gi"}}}, Bindings: map[string]string{"DATABASE_URL": "database.url"}}
	program, err := BuildWorkflow(Definition{Name: "example", Version: "v1", Deployment: spec})
	// A deployment graph remains inert until controller planning and approval.
	if err != nil || program.Kind() != DeploymentWorkflow {
		t.Fatal(err)
	}
	spec.Steps[0].Config["storage"] = "changed"
	retained, err := program.DeploymentSpec()
	// Later caller mutations must not change the built workflow's resource intent.
	if err != nil || retained.Steps[0].Config["storage"] != "1Gi" {
		t.Fatal(retained, err)
	}
	// A deployment definition cannot be smuggled through the private application pod protocol.
	if err := program.Serve(context.Background(), strings.NewReader(""), &bytes.Buffer{}); err == nil {
		t.Fatal("deployment graph served as application code")
	}
}

// TestCommonActivityBuilderPreservesDeploymentProtocol verifies installed packages retain plan/apply/inspect behavior.
func TestCommonActivityBuilderPreservesDeploymentProtocol(t *testing.T) {
	activity, err := BuildActivity(Activity{Deployment: &DeploymentActivity{
		Contract: DeploymentCapability{Name: "database", ConfigSchema: map[string]any{"type": "object"}, OutputSchema: map[string]any{"type": "object"}},
		// Planning returns inert approved input.
		Plan: func(context.Context, DeploymentRequest) (DeploymentPrepared, error) {
			return DeploymentPrepared{Summary: []string{"Create database"}, Payload: json.RawMessage(`{"name":"db"}`)}, nil
		}, // Planning returns inert approved input.
		Apply: func(ctx context.Context, request DeploymentRequest) (DeploymentResult, error) {
			return DeploymentResult{State: request.Prepared, Outputs: map[string]string{"url": "postgres://db"}}, nil
		}, // Apply uses the controller's retained preparation.
		Inspect: func(context.Context, DeploymentRequest) (DeploymentInspection, error) {
			return DeploymentInspection{Status: Uncertain}, nil
		}, // Unknown ownership remains unresolved.
	}})
	// The common builder must accept a complete deployment activity contract.
	if err != nil {
		t.Fatal(err)
	}
	input := `{"version":1,"action":"inspect","key":"owned/database","step":{"id":"database","package":"database"}}`
	var output bytes.Buffer
	// Serve uses the original bounded package exchange so existing controllers can execute it.
	if err := activity.Serve(context.Background(), strings.NewReader(input), &output); err != nil {
		t.Fatal(err)
	}
	// An uncertain inspection cannot manufacture reusable output or retry permission.
	if !strings.Contains(output.String(), `"status":"uncertain"`) {
		t.Fatal(output.String())
	}
	activity.ResumeSafe = true
	// Infrastructure recovery cannot opt into arbitrary checkpoint replay.
	if _, err := BuildActivity(activity); err == nil {
		t.Fatal("deployment activity acquired checkpoint retry authority")
	}
}
