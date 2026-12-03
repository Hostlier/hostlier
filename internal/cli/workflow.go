package cli

import (
	"hostlier/internal/model"
	"net/url"
)

// workflow reviews retained uncertain steps and authorizes explicit metadata reconciliation.
func (s *session) workflow() error {
	// Standalone workflow runs have their own durable execution and history commands.
	if durableWorkflowCommand(s.sub) {
		return s.workflowRunCommand()
	}
	path := "/v1/workflows/" + url.PathEscape(s.target)
	// Listing exposes only safe retained step identities.
	if s.sub == "list" && len(s.parsed.args) == 3 {
		return s.getPrint(path)
	}
	// Inspection and reconciliation both name exactly one application step.
	if len(s.parsed.args) != 4 || (s.sub != "inspect" && s.sub != "reconcile") {
		return model.Err("ARGUMENTS", "Usage: workflow list APP | workflow inspect APP STEP | workflow reconcile APP STEP [--decision retry]")
	}
	return s.inspectOrReconcileWorkflow(path + "/" + url.PathEscape(s.position(3)))
}

// inspectOrReconcileWorkflow fetches fresh recovery evidence before optional reconciliation.
func (s *session) inspectOrReconcileWorkflow(path string) error {
	decision, err := workflowReconcileDecision(s.sub, s.flags["decision"])
	// Validate the optional decision flag before making any remote request.
	if err != nil {
		return err
	}
	var review map[string]any
	// Read authoritative evidence before displaying or approving recovery.
	if err := s.request("GET", path, nil, &review); err != nil {
		return err
	}
	// A failed preview write cannot authorize any mutation.
	if err := s.print(review); err != nil {
		return err
	}
	// Read-only inspection needs no approval.
	if s.sub == "inspect" {
		return nil
	}
	return s.reconcileWorkflow(path, review, decision)
}

// workflowReconcileDecision validates optional operator reset flags for deployment workflow steps.
func workflowReconcileDecision(sub, decision string) (string, error) {
	// Only reconcile accepts the explicit retry reset decision.
	if sub == "reconcile" && decision != "" && decision != "retry" {
		return "", model.Err("ARGUMENTS", "Use --decision retry to clear an uncertain deployment workflow lock")
	}
	return decision, nil
}

// reconcileWorkflow approves the exact observed recovery before requesting a state change.
func (s *session) reconcileWorkflow(path string, review map[string]any, decision string) error {
	// Never reset a resource that inspection independently proved completed.
	if decision == "retry" && review["status"] == "completed" {
		return model.Err("WORKFLOW_RECOVERY", "Step is verified completed; run workflow reconcile without --decision retry")
	}
	// Uncertain outcomes cannot be made successful through user assertion alone.
	if decision == "" && review["status"] == "uncertain" {
		return model.Err("WORKFLOW_UNCERTAIN", "Outcome remains uncertain; verify external resources and run workflow reconcile "+s.target+" "+s.position(3)+" --decision retry to clear the lock")
	}
	prompt := "Apply this verified workflow recovery? [y/N] "
	// Make explicit retry confirmation clear before clearing an uncertain lock.
	if decision == "retry" {
		prompt = "Clear this workflow lock for retry? [y/N] "
	}
	// A new explicit approval covers recovery metadata, not replaying external work.
	if err := s.approve(prompt); err != nil {
		return err
	}
	body := map[string]any{"approved": true, "fingerprint": review["fingerprint"]}
	// Attach the explicit reset decision only when requested by the operator.
	if decision != "" {
		body["decision"] = decision
	}
	var result any
	// The server rechecks package evidence before committing this fingerprint.
	if err := s.request("POST", path, body, &result); err != nil {
		return err
	}
	return s.print(result)
}

// usage reads current runtime measurements independently of deployment mutation.
func (s *session) usage() error {
	// Require a single application rather than guessing a deployment target.
	if len(s.parsed.args) != 2 {
		return model.Err("ARGUMENTS", "Usage: usage APP")
	}
	return s.getPrint("/v1/apps/" + url.PathEscape(s.sub) + "/usage")
}
