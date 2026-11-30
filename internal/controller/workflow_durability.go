package controller

import (
	"encoding/json"
	"errors"
	"time"

	"hostlier/internal/workflowrun"
	"hostlier/pkg/workflow"
)

// deploymentCommitter couples execution history with retained resource ownership atomically.
type deploymentCommitter struct{ controller *Controller }

// CommitWorkflow preserves the same journal revision fence used by private app workers.
func (d deploymentCommitter) CommitWorkflow(run *workflowrun.Run, step *workflowrun.Step, event workflowrun.Event) error {
	return d.controller.store.SaveWorkflow(d.controller.state, run, step, event)
}

// saveOperationWorkflow records deployment lifecycle through the shared durability boundary.
func (c *Controller) saveOperationWorkflow(op *Operation, kind string) error {
	// Non-workflow operations retain their established persistence contract.
	if op.Kind != "deploy" || len(op.Workflow) == 0 {
		return c.store.Save(c.state)
	}
	id := workflowrun.DeploymentID(op.ID)
	run, err := c.store.GetWorkflowRun(id)
	// The first execution receipt is bound to the already approved controller operation.
	if errors.Is(err, workflowrun.ErrNotFound) {
		run = workflowrun.Run{ID: id, Kind: workflowrun.Deployment, OperationID: op.ID, Application: op.Name, Owner: op.Actor, Name: op.Name, CreatedAt: time.Now().UnixMilli()}
	} else if err != nil { // Lost journal data cannot authorize another infrastructure effect.
		return err
	}
	op.WorkflowRunID = id
	run.Status = deploymentRunStatus(op.Status)
	// An operation's diagnostic code is safe metadata; provider errors remain private.
	if op.Error != nil {
		run.Code = op.Error.Code
	}
	// A fresh attempt has one stable controller execution identity.
	if kind == "attempt-started" {
		run.Attempt++
	}
	return workflowrun.Commit(deploymentCommitter{c}, &run, nil, deploymentOperationEvent(op, kind, run.Attempt))
}

// deploymentRunStatus preserves common lifecycle states while infrastructure authority remains separate.
func deploymentRunStatus(status string) string {
	// Interrupted effects need inspection; an explicitly replaced operation has no execution authority.
	switch status {
	case "interrupted": // Recovery cannot infer whether an infrastructure effect happened.
		return "blocked"
	case "superseded": // A later approved operation replaced this historical attempt.
		return "cancelled"
	default: // Queued, running and terminal outcomes use the shared lifecycle names.
		return status
	}
}

// deploymentOperationEvent makes an exported history identify its approved operation without aggregate state.
func deploymentOperationEvent(op *Operation, kind string, attempt int) workflowrun.Event {
	item := workflowrun.Event{Kind: kind, Attempt: attempt}
	// Acceptance records identifiers only; private prepared payloads stay in their existing protected store.
	if kind == "accepted" {
		item.Data, _ = json.Marshal(map[string]string{"kind": workflowrun.Deployment, "operationId": op.ID, "application": op.Name, "planId": op.PlanID, "fingerprint": op.Fingerprint})
	}
	return item
}

// deploymentActivity locates a run and its exact approved activity without synthesizing legacy history.
func (c *Controller) deploymentActivity(plan WorkflowPlan, operationID string) (*workflowrun.Run, *workflowrun.Step, error) {
	op := c.state.Operations[operationID]
	// Reconciliation locates the original accepted plan instead of mutable current configuration.
	if op == nil {
		op = c.workflowOperation(plan)
	}
	// Legacy resources remain recoverable through their original inspection protocol.
	if op == nil || op.WorkflowRunID == "" {
		return nil, nil, nil
	}
	run, err := c.store.GetWorkflowRun(op.WorkflowRunID)
	// A missing new-format journal must not silently fall back to legacy execution.
	if err != nil {
		return nil, nil, err
	}
	index, err := deploymentActivityIndex(op, plan.ID)
	// Only the exact accepted graph can select an activity position.
	if err != nil {
		return nil, nil, err
	}
	step, err := c.store.WorkflowStep(run.ID, index)
	// Failed receipt reads cannot be interpreted as a new resource effect.
	if err != nil {
		return nil, nil, err
	}
	// The controller, rather than authored app code, grants inspection-based recovery.
	if step == nil {
		step = &workflowrun.Step{Index: index, ID: plan.Step.ID, Name: plan.Step.Package, PlanID: plan.ID, Digest: plan.Digest, ResourceKey: plan.Key, Recovery: workflowrun.InspectionRecovery}
	}
	return &run, step, nil
}

// deploymentActivityIndex preserves the approved graph order across retries and lifecycle phases.
func deploymentActivityIndex(op *Operation, id string) (int, error) {
	// Each plan identity belongs to exactly one position in this accepted deployment.
	for index, plan := range op.Workflow {
		// Similar resource names from another release cannot supply execution authority.
		if plan.ID == id {
			return index, nil
		}
	}
	return 0, workflowrun.ErrConflict
}

// reserveDeploymentActivity persists private inputs and ownership before invoking package Apply.
func (c *Controller) reserveDeploymentActivity(plan WorkflowPlan, req workflow.Request, operationID string) error {
	run, step, err := c.deploymentActivity(plan, operationID)
	// Legacy resources retain their conservative durable uncertainty marker.
	if err != nil {
		return err
	}
	// Keep pre-journal resource recovery compatible without fabricating past events.
	if run == nil {
		return c.store.Save(c.state)
	} // No historical events are fabricated for old operations.
	// An already admitted effect requires read-only inspection, never a second Apply.
	if step.Status != "" {
		return workflowrun.ErrConflict
	}
	step.Input, _ = json.Marshal(struct {
		Config map[string]any    `json:"config"`
		Inputs map[string]string `json:"inputs"`
	}{plan.Step.Config, req.Inputs})
	item := workflowrun.BeginActivity(run, step)
	return workflowrun.Commit(deploymentCommitter{c}, run, step, item)
}

// completeDeploymentActivity commits both reusable output and the resource's independent ownership receipt.
func (c *Controller) completeDeploymentActivity(plan WorkflowPlan, result workflow.Result, operationID string, reused bool) error {
	run, step, err := c.deploymentActivity(plan, operationID)
	// Never acknowledge completion when the corresponding durable receipt is unavailable.
	if err != nil {
		return err
	}
	// Keep pre-journal resource recovery compatible without fabricating past events.
	if run == nil {
		return c.store.Save(c.state)
	} // Existing installations retain legacy resource compatibility.
	// Post-readiness traversal revisits completed predecessors without appending duplicate completion.
	if reused && step.Status == "completed" {
		return nil
	}
	data, err := json.Marshal(result)
	// Invalid output cannot become a reusable activity receipt.
	if err != nil {
		return err
	}
	run.Steps = max(run.Steps, step.Index+1)
	item := workflowrun.CompleteActivity(step, data)
	// Reuse is visible without pretending that Apply ran in this deployment.
	if reused {
		item.Kind = "activity-reused"
	}
	return workflowrun.Commit(deploymentCommitter{c}, run, step, item)
}

// absentDeploymentActivity retains inspection evidence while releasing only the uncertain resource claim.
func (c *Controller) absentDeploymentActivity(plan WorkflowPlan) error {
	run, step, err := c.deploymentActivity(plan, "")
	// Unavailable history cannot authorize forgetting an uncertain effect.
	if err != nil {
		return err
	}
	// Keep pre-journal resource recovery compatible without fabricating past events.
	if run == nil {
		return c.store.Save(c.state)
	} // Preserve original recovery for pre-journal installations.
	step.Status = "not_started"
	return workflowrun.Commit(deploymentCommitter{c}, run, step, workflowrun.Event{Kind: "activity-absent", Step: step.ID, Attempt: step.Attempt})
}

// recoverDeploymentWorkflows records interrupted controller attempts without scheduling private app pods.
func (c *Controller) recoverDeploymentWorkflows() error {
	// Only operations already linked to the common journal need recovery transitions.
	for _, op := range c.state.Operations {
		// Legacy resource records retain their original recovery protocol.
		if op.WorkflowRunID == "" {
			continue
		}
		// Recovery and retained ownership share the same atomic state snapshot.
		if err := c.recoverDeploymentWorkflow(op); err != nil {
			return err
		}
	}
	return nil
}

// recoverDeploymentWorkflow repairs a failed transition later retained by the ordinary controller snapshot.
func (c *Controller) recoverDeploymentWorkflow(op *Operation) error {
	run, err := c.store.GetWorkflowRun(op.WorkflowRunID)
	// A linked journal cannot silently disappear or be replaced by an invented execution.
	if err != nil {
		return err
	}
	// Reopening an already synchronized operation must not append duplicate recovery events.
	if run.Status == deploymentRunStatus(op.Status) {
		return nil
	}
	return c.saveOperationWorkflow(op, "execution-recovered")
}
