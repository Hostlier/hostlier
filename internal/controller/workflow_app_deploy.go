package controller

import (
	"context"
	"errors"
	"net/http"

	"hostlier/internal/model"
	"hostlier/internal/workflowrun"
)

// workflowAppPlanChanges builds the reviewable plan summary for a consolidated kind: workflow deployment.
func workflowAppPlanChanges(spec model.Project, refs map[string]SecretRef, warnings []string) map[string]any {
	wf := model.WorkflowAppTarget(spec)
	changes := map[string]any{
		"kind":      model.WorkflowKind,
		"runtime":   "k3s",
		"workflow":  map[string]any{"package": wf.Package, "digest": wf.Digest, "timeoutSeconds": wf.TimeoutSeconds},
		"resources": spec.Resources,
		"secrets":   refs,
		"warnings":  warnings,
	}
	// Include optional built-in cron scheduling details in the reviewable plan summary.
	if spec.Schedule != "" {
		changes["schedule"] = spec.Schedule
		changes["timeZone"] = spec.TimeZone
	}
	// Include optional user-exposed HTTP API configuration in the plan summary.
	if spec.API != nil {
		changes["url"] = spec.API.Route
		changes["api"] = map[string]any{
			"route":           spec.API.Route,
			"authMode":        spec.API.Auth.Mode,
			"syncWaitSeconds": spec.API.SyncWaitSeconds,
			"allowSignals":    spec.API.AllowSignals,
			"allowCancel":     spec.API.AllowCancel,
		}
	}
	return changes
}

// executeWorkflowAppDeployment reconciles a kind: workflow's optional schedule, API gateway route, and edge route.
func (c *Controller) executeWorkflowAppDeployment(input operationInput) operationResult {
	op := input.operation
	// Fail fast when the controller does not have a durable workflow execution engine configured.
	if c.workflowRuns == nil {
		return operationResult{err: model.Err("UNSUPPORTED_RUNTIME", "Durable workflows require the k3s private-pod runtime")}
	}
	// Register or remove the optional cron schedule on the unified workflow scheduler.
	if err := c.reconcileWorkflowAppSchedule(op); err != nil {
		return operationResult{err: err}
	}
	// Publish or withdraw the public HTTPS edge route when api.route is configured.
	if err := c.reconcileWorkflowAppEdgeRoute(c.ctx, op.Spec); err != nil {
		return operationResult{err: err}
	}
	deployment := model.Deployment{Name: op.Spec.Name, Status: "running", URL: op.Spec.Route}
	return operationResult{deployment: deployment, deployed: true}
}

// reconcileWorkflowAppSchedule keeps the unified cron scheduler aligned with kind: workflow.schedule.
func (c *Controller) reconcileWorkflowAppSchedule(op *Operation) error {
	// Remove any previously registered schedule when the workflow no longer declares one.
	if op.Spec.Schedule == "" {
		return c.deleteWorkflowSchedule(op.Spec.Name)
	}
	_, err := c.upsertWorkflowCron(op.Spec.Name, op.Spec.Name, "", op.Actor, op.ID, op.Spec, op.SecretRefs)
	return err
}

// reconcileWorkflowAppEdgeRoute publishes a route-only edge entry pointing to the workflow API loopback gateway.
func (c *Controller) reconcileWorkflowAppEdgeRoute(ctx context.Context, spec model.Project) error {
	pub, ok := c.opts.Runtime.(model.RouteRuntime)
	// Skip edge publication on in-memory test runtimes that do not implement RouteRuntime.
	if !ok {
		return nil
	}
	// Withdraw any prior edge route when api.route is removed from the workflow.
	if !model.HasWorkflowAPI(spec) {
		return pub.RemoveRoute(ctx, spec.Name)
	}
	upstream := model.WorkflowAPIAddress
	// Prefer the gateway's bound loopback address when an ephemeral test port is active.
	if c.workflowAPI != nil && c.workflowAPI.addr != "" {
		upstream = c.workflowAPI.addr
	}
	return pub.PublishRoute(ctx, spec, upstream)
}

// maybeExecuteWorkflowAppAction handles lifecycle actions for kind: workflow apps without touching container runtimes.
func (c *Controller) maybeExecuteWorkflowAppAction(op *Operation) (bool, error) {
	c.mu.Lock()
	app := c.state.Applications[op.Name]
	var spec model.Project
	isWorkflow := app != nil && app.Spec.Kind == model.WorkflowKind
	// Snapshot the workflow spec while holding c.mu before invoking runtime operations.
	if isWorkflow {
		spec = app.Spec
	}
	c.mu.Unlock()
	// Let non-workflow applications follow the normal container runtime lifecycle path.
	if !isWorkflow {
		return false, nil
	}
	return true, c.executeWorkflowAppAction(op, spec)
}

// executeWorkflowAppAction handles stop, start, restart, and delete lifecycle actions on kind: workflow deployments.
func (c *Controller) executeWorkflowAppAction(op *Operation, spec model.Project) error {
	// Delete tears down both the persisted cron schedule and any published edge route.
	if op.Action == "delete" {
		// Remove the workflow's cron schedule before withdrawing its public route.
		if err := c.deleteWorkflowSchedule(op.Name); err != nil {
			return err
		}
		return c.removeWorkflowAppEdgeRoute(op.Name)
	}
	// Stop withdraws the public HTTPS edge route and pauses any attached cron schedule while retaining the spec.
	if op.Action == "stop" {
		if err := c.setWorkflowSchedulePaused(op.Name, true); err != nil {
			return err
		}
		return c.removeWorkflowAppEdgeRoute(op.Name)
	}
	// Start and restart restore the cron schedule (if any) and public edge route when the workflow exposes an API.
	if spec.Schedule != "" {
		if err := c.setWorkflowSchedulePaused(op.Name, false); err != nil {
			return err
		}
	}
	if model.HasWorkflowAPI(spec) {
		return c.reconcileWorkflowAppEdgeRoute(c.ctx, spec)
	}
	return nil
}

// setWorkflowSchedulePaused pauses or resumes an optional workflow cron schedule without failing if none exists.
func (c *Controller) setWorkflowSchedulePaused(target string, paused bool) error {
	c.workflowCronMu.Lock()
	defer c.workflowCronMu.Unlock()
	schedule, err := c.store.GetWorkflowSchedule(target)
	if err != nil {
		if errors.Is(err, workflowrun.ErrNotFound) {
			return nil
		}
		return err
	}
	if paused {
		schedule.Paused = true
		if err := c.store.SaveWorkflowSchedule(schedule); err != nil {
			return err
		}
		c.wakeWorkflowCrons()
		return nil
	}
	return c.resumeWorkflowCronSchedule(schedule)
}

// removeWorkflowAppEdgeRoute withdraws a workflow's route-only HTTPS edge rule when supported by the runtime.
func (c *Controller) removeWorkflowAppEdgeRoute(name string) error {
	// Skip edge removal on runtimes without a route publisher.
	if pub, ok := c.opts.Runtime.(model.RouteRuntime); ok {
		return pub.RemoveRoute(c.ctx, name)
	}
	return nil
}

// deleteWorkflowSchedule removes an optional workflow cron schedule under the scheduler mutex.
func (c *Controller) deleteWorkflowSchedule(target string) error {
	c.workflowCronMu.Lock()
	err := c.store.DeleteWorkflowSchedule(target)
	c.workflowCronMu.Unlock()
	// Wake the cron scheduler loop so removed schedules stop firing immediately.
	if err == nil {
		c.wakeWorkflowCrons()
	}
	return err
}

// authenticateWorkflowAPICaller verifies standard Hostlier API credentials for controller-authenticated workflow APIs.
func (c *Controller) authenticateWorkflowAPICaller(r *http.Request) (string, error) {
	actor, err := c.authenticate(r, false, false)
	// Reject invalid or expired controller credentials before checking permissions.
	if err != nil {
		return "", err
	}
	return actor, nil
}
