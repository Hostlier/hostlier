package controller

import (
	"testing"

	"hostlier/internal/model"
	"hostlier/internal/workflowrun"
	"hostlier/pkg/workflow"
)

// TestWorkflowRestartRepairsLaterDeploymentFailure covers a failed journal write followed by another snapshot.
func TestWorkflowRestartRepairsLaterDeploymentFailure(t *testing.T) {
	root := t.TempDir()
	id := seedDeploymentTransitionGap(t, root)
	c := newTestController(t, root, &recordingRuntime{}, nil)
	run, err := c.store.GetWorkflowRun(id)
	// The queued receipt must converge to the durably retained failure before maintenance resumes.
	if err != nil || run.Status != "failed" || run.Code != "STATE_WRITE_FAILED" {
		t.Fatal(run, err)
	}
	// Failed deployments retain history but do not claim an active workflow execution.
	if err := c.controllerWorkflowsIdle(); err != nil {
		t.Fatal("stale deployment receipt blocks maintenance", err)
	}
	closeController(t, c)
	reopened := newTestController(t, root, &recordingRuntime{}, nil)
	defer closeController(t, reopened)
	again, err := reopened.store.GetWorkflowRun(id)
	// Recovery is idempotent even across repeated controller restarts.
	if err != nil || again.Revision != run.Revision {
		t.Fatal(run, again, err)
	}
}

// seedDeploymentTransitionGap models an accepted run whose failure reached a later aggregate snapshot.
func seedDeploymentTransitionGap(t *testing.T, root string) string {
	t.Helper()
	c := newTestController(t, root, &recordingRuntime{}, nil)
	defer closeController(t, c)
	c.mu.Lock()
	defer c.mu.Unlock()
	op := &Operation{ID: "failed-transition", Kind: "deploy", Name: "sample", Status: "queued", Actor: "local", Workflow: []WorkflowPlan{{ID: "approved-step", Step: workflow.Step{ID: "database", Package: "database"}}}}
	c.state.Operations[op.ID] = op
	// Acceptance is atomic; no execution starts in this failure fixture.
	if err := c.saveOperationWorkflow(op, "accepted"); err != nil {
		t.Fatal(err)
	}
	op.Status = "failed"
	op.Error = &model.Error{Code: "STATE_WRITE_FAILED", Message: "Unable to persist execution state"}
	// Another controller mutation can persist the failure after the journal transition failed.
	if err := c.store.Save(c.state); err != nil {
		t.Fatal(err)
	}
	return workflowrun.DeploymentID(op.ID)
}
