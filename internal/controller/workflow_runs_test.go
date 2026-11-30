package controller

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hostlier/internal/model"
	"hostlier/internal/workflowrun"
)

// workflowTestRuntime provides a pod capability without granting any host execution path.
type workflowTestRuntime struct{ recordingRuntime }

// ExecuteWorkflow must never be called by read-only or unapproved API tests.
func (*workflowTestRuntime) ExecuteWorkflow(context.Context, model.WorkflowExecution, io.Reader, io.Writer) error {
	return errors.New("unexpected workflow execution")
}

// CleanupWorkflow has no external resources in this fixture.
func (*workflowTestRuntime) CleanupWorkflow(context.Context, model.WorkflowExecution) error {
	return nil
}

// TestWorkflowAPIRequiresPodRuntime verifies unsupported controllers cannot fall back to host execution.
func TestWorkflowAPIRequiresPodRuntime(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
	defer closeController(t, c)
	_, body := humanHTTP(t, c, true, "POST", "/v1/workflow-runs", map[string]any{}, "", "")
	data, _ := json.Marshal(body)
	// The API must describe the missing execution boundary rather than return an empty success.
	if !strings.Contains(string(data), "UNSUPPORTED_RUNTIME") {
		t.Fatal(body)
	}
}

// TestWorkflowAPIProtectsHistoryAndApproval verifies private data and execution authority separately.
func TestWorkflowAPIProtectsHistoryAndApproval(t *testing.T) {
	c := newTestController(t, t.TempDir(), &workflowTestRuntime{}, time.Now)
	defer closeController(t, c)
	f := attachHumanFixture(t, c)
	run := workflowrun.Run{ID: strings.Repeat("a", 64), Owner: "owner", Status: "failed", Request: workflowrun.Start{Input: json.RawMessage(`"private workflow input"`)}}
	// Seed retained history without constructing a pod or bypassing a mutation API.
	if err := c.store.CommitWorkflow(&run, nil, workflowrun.Event{Kind: "accepted", Data: run.Request.Input}); err != nil {
		t.Fatal(err)
	}
	c.state.Clients["owner"] = &Client{ID: "owner"}
	c.state.Clients["other"] = &Client{ID: "other"}
	request := httptest.NewRequest("GET", "/v1/workflow-runs/"+run.ID+"/history", nil)
	// A different administrator must not read another identity's private history.
	if _, err := c.apiWorkflowRuns(request, []string{"v1", "workflow-runs", run.ID, "history"}, "other"); err == nil {
		t.Fatal("cross-owner history disclosed")
	}
	history, err := c.apiWorkflowRuns(request, []string{"v1", "workflow-runs", run.ID, "history"}, "owner")
	// The owning identity can deliberately read its private journal.
	if err != nil || len(history.([]workflowrun.Event)) != 1 {
		t.Fatal("owner history unavailable", err)
	}
	_, body := humanHTTP(t, c, true, "GET", "/v1/workflow-runs/"+run.ID, nil, "", "")
	data, _ := json.Marshal(body)
	// Ordinary receipts must not contain application inputs, outputs or checkpoints.
	if strings.Contains(string(data), "private workflow input") {
		t.Fatal("private input in receipt")
	}
	status, body := humanHTTP(t, c, false, "POST", "/v1/workflow-runs", workflowrun.Start{RequestID: "new", Package: "example", Digest: strings.Repeat("b", 64), Input: json.RawMessage(`{}`)}, f.token, "")
	data, _ = json.Marshal(body)
	// Existing independent human approval must run before package preparation or pod admission.
	if status == 200 || !strings.Contains(string(data), "APPROVAL") {
		t.Fatal("workflow start bypassed approval", status, body)
	}
}

// TestWorkflowMaintenanceWaitsForCleanup verifies runtime replacement respects durable pod ownership.
func TestWorkflowMaintenanceWaitsForCleanup(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
	defer closeController(t, c)
	run := workflowrun.Run{ID: strings.Repeat("c", 64), Owner: "owner", Status: "cleanup", Outcome: "cancelled"}
	// Even an unsupported runtime must retain outstanding ownership from a previous configuration.
	if err := c.store.CommitWorkflow(&run, nil, workflowrun.Event{Kind: "cancel-requested"}); err != nil {
		t.Fatal(err)
	}
	// Maintenance cannot race a namespace whose deletion has not been confirmed.
	if err := c.controllerWorkflowsIdle(); err == nil {
		t.Fatal("maintenance ignored pending workflow cleanup")
	}
}

// TestWorkflowResultRequiresOwnerAndDurableSuccess protects the new typed SDK result endpoint.
func TestWorkflowResultRequiresOwnerAndDurableSuccess(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
	defer closeController(t, c)
	run := workflowrun.Run{ID: strings.Repeat("d", 64), Owner: "owner", Status: "cleanup", Outcome: "succeeded", Result: json.RawMessage(`{"total":60}`)}
	// A completed worker result is not yet a successful run while cleanup is pending.
	if err := c.store.CommitWorkflow(&run, nil, workflowrun.Event{Kind: "finished"}); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("GET", "/v1/workflow-runs/"+run.ID+"/result", nil)
	parts := []string{"v1", "workflow-runs", run.ID, "result"}
	// The local protected listener has read authority but cannot bypass successful cleanup.
	if _, err := c.apiWorkflowRuns(request, parts, "local"); err == nil {
		t.Fatal("result published before durable cleanup")
	}
	run.Status = "succeeded"
	// Commit cleanup completion before publishing the result to the SDK.
	if err := c.store.CommitWorkflow(&run, nil, workflowrun.Event{Kind: "cleanup-completed"}); err != nil {
		t.Fatal(err)
	}
	assertWorkflowResultOwner(t, c, request, parts, run.Result)
}

// assertWorkflowResultOwner checks explicit output access independently of run metadata.
func assertWorkflowResultOwner(t *testing.T, c *Controller, request *http.Request, parts []string, want json.RawMessage) {
	t.Helper()
	c.mu.Lock()
	c.state.Clients["owner"] = &Client{ID: "owner"}
	c.state.Clients["other"] = &Client{ID: "other"}
	c.mu.Unlock()
	// A different administrator cannot retrieve private workflow outputs.
	if _, err := c.apiWorkflowRuns(request, parts, "other"); err == nil {
		t.Fatal("cross-owner result disclosed")
	}
	result, err := c.apiWorkflowRuns(request, parts, "owner")
	// The owning SDK receives the original typed JSON after durable success.
	if err != nil || string(result.(json.RawMessage)) != string(want) {
		t.Fatal(result, err)
	}
}
