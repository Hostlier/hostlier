package controller

import (
	"context"

	"hostlier/internal/config"
	"hostlier/internal/model"
	"hostlier/pkg/workflow"
)

// A runner without explicit teardown support must never receive cleanup as an Apply.
type workflowPurger interface {
	PurgePinned(context.Context, workflow.Request, string) error
}

type postgresPurge struct {
	request workflow.Request
	digest  string
}

// postgresPurgePending checks only this application's durable teardown markers under the state lock.
func (c *Controller) postgresPurgePending(app *Application) bool {
	// Applications without package steps cannot have partially removed workflow databases.
	if app.Spec.Workflow == nil {
		return false
	}
	// All steps in a single purge are fenced together before the first SQL mutation.
	for _, step := range app.Spec.Workflow.Steps {
		record := c.state.WorkflowRecords[c.state.WorkflowNamespace+"/"+app.Name+"/"+step.ID]
		// Only a successfully removed runtime may resume directly at package cleanup.
		if record != nil && record.Status == "purging" {
			return true
		}
	}
	return false
}

// postgresPurges binds permanent deletion to the deployed policy and original protected package receipt.
// The caller holds the state lock. Nothing in the incoming purge request can select a SQL target.
func (c *Controller) postgresPurges(app *Application) ([]postgresPurge, error) {
	var tasks []postgresPurge
	// Customer URLs and apps without workflow resources have no package ownership to release.
	if app.Spec.Workflow == nil {
		return nil, nil
	}
	// Only explicitly opted-in, retained database steps participate in app teardown.
	for _, step := range app.Spec.Workflow.Steps {
		// Other packages, local instances, and legacy databases retain their existing policy.
		if step.Package != "postgres" || step.Config["mode"] != "new-database" || step.Config["dropOnPurge"] != true {
			continue
		}
		key := c.state.WorkflowNamespace + "/" + app.Name + "/" + step.ID
		record := c.state.WorkflowRecords[key]
		// A partially completed purge can resume, but an uncertain provisioning operation cannot authorize destruction.
		if record == nil || record.Package != "postgres" || record.PlanID == "" || record.SpecHash != config.Fingerprint(step) ||
			(record.Status != "succeeded" && record.Status != "purging") {
			return nil, model.Err("PACKAGE_PURGE_FAILED", "PostgreSQL ownership evidence is unavailable")
		}
		plan, err := c.originalWorkflowPlan(key, record)
		// Never substitute a current package digest or an unreviewed secret revision.
		if err != nil || len(plan.Digest) != 64 || step.Phase != "" || step.Hook != "" || step.Lifecycle == "managed" || len(step.Inputs) != 0 {
			return nil, model.Err("PACKAGE_PURGE_FAILED", "Original PostgreSQL approval is unavailable")
		}
		req, err := c.recoveryRequest(plan, plan.SecretRefs)
		// Do not expose protected state or secret names in failure responses.
		if err != nil {
			return nil, model.Err("PACKAGE_PURGE_FAILED", "Approved PostgreSQL inputs are unavailable")
		}
		result, err := c.workflowResult(record)
		// The encrypted result proves successful creation, beyond the mere existence of a plan.
		if err != nil || !workflow.ValidResult(result) {
			return nil, model.Err("PACKAGE_PURGE_FAILED", "PostgreSQL ownership receipt is unavailable")
		}
		req.Action, req.Previous = "purge", result.State
		tasks = append(tasks, postgresPurge{request: req, digest: plan.Digest})
	}
	return tasks, nil
}

// purgePostgresSteps runs after runtime teardown under the operation serializer, outside the state lock.
func (c *Controller) purgePostgresSteps(name string, tasks []postgresPurge) error {
	runner, ok := c.opts.Packages.(workflowPurger)
	// A missing capability must leave the app and its recovery state intact.
	if !ok {
		return model.Err("PACKAGE_PURGE_FAILED", "PostgreSQL package cleanup is unavailable")
	}
	c.mu.Lock()
	// Runtime teardown already succeeded, so inventory must no longer advertise a running application.
	c.state.Applications[name].Status = "deleted"
	// Fence reuse of credentials before a crash or partial drop can invalidate a successful record.
	for _, task := range tasks {
		c.state.WorkflowRecords[task.request.Key].Status = "purging"
	}
	c.state.Generation++
	err := c.store.Save(c.state)
	c.mu.Unlock()
	// Persistence must precede irreversible provider operations.
	if err != nil {
		return model.Err("PACKAGE_PURGE_FAILED", "Could not persist PostgreSQL cleanup intent")
	}
	// A retry rechecks the original object IDs, including when an earlier step already succeeded.
	for _, task := range tasks {
		// Package diagnostics are private and cannot be included in a public job receipt.
		if err := runner.PurgePinned(c.ctx, task.request, task.digest); err != nil {
			return model.Err("PACKAGE_PURGE_FAILED", "PostgreSQL cleanup incomplete. Check package and database ownership before retrying purge")
		}
	}
	return nil
}
