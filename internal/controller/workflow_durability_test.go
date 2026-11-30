package controller

import (
	"path/filepath"
	"testing"

	"hostlier/internal/workflowrun"
	"hostlier/pkg/workflow"
)

// TestDeploymentUsesUnifiedWorkflowJournal exercises actual installed package execution and shared history.
func TestDeploymentUsesUnifiedWorkflowJournal(t *testing.T) {
	root := t.TempDir()
	installWorkflowFixture(t, root)
	c := newTestController(t, root, &recordingRuntime{}, nil)
	defer closeController(t, c)
	call(t, c, true, "PUT", "/v1/secrets/fused-token", map[string]any{"value": "private-input", "requestId": "secret"}, "")
	spec := project()
	spec.Workflow = workflowSpec(filepath.Join(root, "effects"))
	_, plan := call(t, c, true, "POST", "/v1/plans", map[string]any{"spec": spec}, "")
	op := resourceApply(t, c, plan, "first")
	// The existing deployment pipeline must still finish with its original runtime semantics.
	if op["status"] != "succeeded" {
		t.Fatal(op)
	}
	id, _ := op["workflowRunId"].(string)
	run, err := c.store.GetWorkflowRun(id)
	// The operation's common run exposes the same durable status and activity count as app workflows.
	if err != nil || run.Kind != workflowrun.Deployment || run.Status != "succeeded" || run.Steps != 2 {
		t.Fatal(run, err)
	}
	assertDeploymentActivities(t, c, run)
	// App lifecycle endpoints must not reinterpret deployment resource ownership as disposable pod state.
	status, _ := call(t, c, true, "POST", "/v1/workflow-runs/"+id+"/resume", map[string]any{}, "")
	// Reconciliation remains independently reviewed.
	if status == 200 {
		t.Fatal("deployment journal granted app retry authority")
	} // Reconciliation remains independently reviewed.
	_, secondPlan := call(t, c, true, "POST", "/v1/plans", map[string]any{"spec": spec}, "")
	second := resourceApply(t, c, secondPlan, "second")
	// A subsequent deployment gets its own run while retaining the existing owned resources.
	if second["status"] != "succeeded" || second["workflowRunId"] == id {
		t.Fatal(second)
	}
	assertDeploymentReuse(t, c, second["workflowRunId"].(string))
}

// TestDeploymentReconciliationUpdatesUnifiedHistory restores verified output in the original failed run.
func TestDeploymentReconciliationUpdatesUnifiedHistory(t *testing.T) {
	c, _, _, _, _ := failedRecoveryFixture(t)
	runs, err := c.store.WorkflowRuns(workflowrun.Deployment, false, 10)
	// The actual failed subprocess must already have a retained deployment execution.
	if err != nil || len(runs) != 1 || runs[0].Status != "failed" {
		t.Fatal(runs, err)
	}
	review := recoveryPreview(t, c, workflow.Completed)
	status, result := reconcileRecovery(t, c, review, true)
	// Recovery still requires fresh authoritative evidence and an independent approval.
	if status != 200 {
		t.Fatal(status, result)
	}
	assertReconciledDeploymentActivity(t, c, runs[0].ID)
	history, err := c.store.WorkflowHistory(runs[0].ID, 0, 50)
	// The recovered result is appended after the failed execution, preserving the observed sequence.
	if err != nil || len(history) == 0 || history[len(history)-1].Kind != "activity-completed" {
		t.Fatal(history, err)
	}
}

// assertReconciledDeploymentActivity checks that inspected output retains the original attempt identity.
func assertReconciledDeploymentActivity(t *testing.T, c *Controller, id string) {
	t.Helper()
	step, err := c.store.WorkflowStep(id, 1)
	// Inspection recovers output without another activity attempt or package Apply.
	if err != nil || step == nil {
		t.Fatal(step, err)
	}
	// Retain the original recovery policy and effect identity.
	if step.Status != "completed" || step.Attempt != 1 || step.Recovery != workflowrun.InspectionRecovery {
		t.Fatal(step)
	}
}

// assertDeploymentActivities checks stable resource ownership separately from per-run receipts.
func assertDeploymentActivities(t *testing.T, c *Controller, run workflowrun.Run) {
	t.Helper()
	// Each dependency has its own completed private output and inspection recovery contract.
	for index := 0; index < run.Steps; index++ {
		step, err := c.store.WorkflowStep(run.ID, index)
		// No completed dependency may disappear from history.
		if err != nil || step == nil {
			t.Fatal("missing activity receipt", err)
		} // No completed dependency may disappear from history.
		if step.Status != "completed" || step.Recovery != workflowrun.InspectionRecovery || step.ResourceKey == "" {
			t.Fatal(step)
		} // Infrastructure effects retain ownership outside the run.
	}
}

// assertDeploymentReuse distinguishes resource reuse from invoking package Apply again.
func assertDeploymentReuse(t *testing.T, c *Controller, id string) {
	t.Helper()
	history, err := c.store.WorkflowHistory(id, 0, 50)
	// A reused deployment still has a complete independent execution history.
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, event := range history { // Count reuse receipts without treating them as new effects.
		if event.Kind == "activity-reused" {
			count++
		} // Completed ownership survives the preceding run.
	}
	// No resource should be reprovisioned.
	if count != 2 {
		t.Fatal("expected two reused activity receipts", history)
	} // No resource should be reprovisioned.
}
