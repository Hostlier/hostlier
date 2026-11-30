package workflowkit

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// requestFunction exercises the public transport boundary without a running controller.
type requestFunction func(context.Context, string, string, any, any) error

// Request preserves the exact Go context and JSON-compatible input supplied by the client.
func (f requestFunction) Request(ctx context.Context, method, path string, input, output any) error {
	return f(ctx, method, path, input, output)
}

// copyReply emulates the controller's typed JSON response boundary.
func copyReply(value, output any) error {
	data, err := json.Marshal(value)
	// Invalid fixtures cannot fabricate a response.
	if err != nil {
		return err
	}
	return json.Unmarshal(data, output)
} // Invalid fixtures cannot fabricate a response.

// TestRunExistingWorkflowWithContextAndTypedInput verifies submission, waiting and private typed results.
func TestRunExistingWorkflowWithContextAndTypedInput(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var paths []string
	// Preserve caller context while recording the exact ordered controller requests.
	client := NewClient(requestFunction(func(received context.Context, method, path string, input, output any) error {
		// Go context values must never become serialized workflow input.
		if received != ctx {
			t.Fatal("request lost caller context")
		}
		paths = append(paths, path)
		return workflowSubmissionReply(t, path, input, output)
	}))
	input := struct {
		Values []int `json:"values"`
	}{[]int{10, 20}}
	output, run, err := RunAndWait[any, map[string]int](ctx, client, "sum", input, RunOptions{RequestID: "batch-1"})
	// Typed output is returned only after the durable run reaches success.
	if err != nil || run.ID != "run" || output["total"] != 30 {
		t.Fatal(output, run, err)
	}
	// Submission, approval execution and observation are separate, ordered requests.
	if !reflect.DeepEqual(paths, []string{"/v1/packages", "/v1/approvals", "/v1/approvals/approval/execute", "/v1/workflow-runs/run", "/v1/workflow-runs/run/result"}) {
		t.Fatal(paths)
	}
}

// TestWorkflowClientReturnsPendingApproval prevents SDK calls from bypassing independent owner review.
func TestWorkflowClientReturnsPendingApproval(t *testing.T) {
	calls := 0
	// Observe every transport call to detect unexpected mutations.
	client := NewClient(requestFunction(func(ctx context.Context, method, path string, input, output any) error {
		calls++
		// A pending approval must be the only request; no execution capability has been granted.
		if path != "/v1/approvals" {
			t.Fatal("pending approval executed", path)
		}
		return copyReply(map[string]string{"id": "review-1", "status": "pending"}, output)
	}))
	_, err := client.RunWorkflow(context.Background(), "sum", map[string]int{"value": 10}, RunOptions{RequestID: "one", Digest: strings.Repeat("a", 64)})
	var pending *ApprovalRequired
	// The caller can retain this identity and resume after the owner has reviewed it.
	if !errors.As(err, &pending) || pending.ID != "review-1" || calls != 1 {
		t.Fatal(err, calls)
	}
}

// TestWorkflowWaitCancellationLeavesRunActive verifies Go cancellation affects observation only.
func TestWorkflowWaitCancellationLeavesRunActive(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Observe every transport call to detect unexpected mutations.
	client := NewClient(requestFunction(func(ctx context.Context, method, path string, input, output any) error {
		// Cancelling a wait must never call the workflow cancellation endpoint.
		if method != "GET" || path != "/v1/workflow-runs/run" {
			t.Fatal("wait changed execution authority")
		}
		cancel()
		return copyReply(Run{ID: "run", Status: "running"}, output)
	}))
	run, err := client.Wait(ctx, "run")
	// Retain the accepted identity so another caller can reconnect later.
	if !errors.Is(err, context.Canceled) || run.ID != "run" {
		t.Fatal(run, err)
	}
}

// TestCancelledWorkflowSubmissionDoesNotContactController verifies cancellation before admission.
func TestCancelledWorkflowSubmissionDoesNotContactController(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// Even package lookup must obey cancellation.
	client := NewClient(requestFunction(func(context.Context, string, string, any, any) error {
		t.Fatal("cancelled submission reached transport")
		return nil
	})) // Even package lookup must obey cancellation.
	_, err := client.RunWorkflow(ctx, "sum", nil, RunOptions{RequestID: "one"})
	// Go contexts are transport control, not serialized workflow arguments.
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// TestWorkflowWaitRetainsIdentityOnTransportFailure allows reconnecting after any failed observation.
func TestWorkflowWaitRetainsIdentityOnTransportFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	run, err := NewClient(nil).Wait(ctx, "accepted-run")
	// A cancelled first poll must not discard the receipt needed to reconnect.
	if !errors.Is(err, context.Canceled) || run.ID != "accepted-run" {
		t.Fatal(run, err)
	}
}

// TestDeploymentExecutionAcceptsInitialReceipt preserves the operation ID returned by plan application.
func TestDeploymentExecutionAcceptsInitialReceipt(t *testing.T) {
	var accepted DeploymentExecution
	// Initial acceptance and later status responses use different existing operation ID keys.
	if err := json.Unmarshal([]byte(`{"operationId":"operation","workflowRunId":"run"}`), &accepted); err != nil {
		t.Fatal(err)
	}
	// Both identities are needed to observe deployment and its shared history.
	if accepted.ID != "operation" || accepted.WorkflowRunID != "run" {
		t.Fatal(accepted)
	}
	var observed DeploymentExecution
	// The normal operation view must remain compatible with the same SDK result type.
	if err := json.Unmarshal([]byte(`{"id":"operation","status":"succeeded","workflowRunId":"run"}`), &observed); err != nil {
		t.Fatal(err)
	}
	// Observation cannot erase the original durable execution identity.
	if observed.ID != accepted.ID || observed.Status != "succeeded" || observed.WorkflowRunID != accepted.WorkflowRunID {
		t.Fatal(observed)
	}
}

// workflowSubmissionReply returns fixtures at the same boundaries as a signed controller connection.
func workflowSubmissionReply(t *testing.T, path string, input, output any) error {
	t.Helper()
	// Model the actual controller boundaries from inventory through private result.
	switch path {
	case "/v1/packages": // Resolve installed bytes before approval.
		return copyReply([]map[string]string{{"name": "sum", "digest": strings.Repeat("a", 64)}}, output) // Resolve installed bytes before approval.
	case "/v1/approvals": // Verify the concrete reviewed request contains typed values and stable retry identity.
		raw, _ := json.Marshal(input)
		// Review includes both caller input and a stable retry identity.
		if !strings.Contains(string(raw), `"values":[10,20]`) || !strings.Contains(string(raw), `"requestId":"batch-1"`) {
			t.Fatal("input missing from approval", string(raw))
		}
		return copyReply(map[string]string{"id": "approval", "status": "approved"}, output)
	case "/v1/approvals/approval/execute": // Execute retained approved input.
		return copyReply(Run{ID: "run", Status: "queued"}, output) // Execute only retained approved input.
	case "/v1/workflow-runs/run":
		return copyReply(Run{ID: "run", Status: "succeeded"}, output) // Observe the same accepted identity.
	case "/v1/workflow-runs/run/result":
		return copyReply(map[string]int{"total": 30}, output) // Retrieve output through its explicit private-data endpoint.
	default:
		return errors.New("unexpected controller mutation") // No implicit cancellation or second submission is allowed.
	}
}
