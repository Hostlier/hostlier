package workflowkit

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
)

// ApprovalRequired returns a resumable approval identity without auto-approving execution.
type ApprovalRequired struct {
	ID     string
	Status string
}

// Error contains review metadata only, never workflow input or credentials.
func (e *ApprovalRequired) Error() string {
	return "workflow execution requires owner approval: " + e.ID + " (" + e.Status + ")"
}

// mutate prepares an exact controller approval before any effectful request is executed.
func (c *Client) mutate(ctx context.Context, path string, input, output any) error {
	var approval struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	// The existing approval endpoint binds method, path and full private input to the owner review.
	if err := c.request(ctx, "POST", "/v1/approvals", map[string]any{"method": "POST", "path": path, "body": input}, &approval); err != nil {
		return err
	}
	// An incomplete receipt cannot authorize a speculative direct mutation.
	if approval.ID == "" {
		return errors.New("controller returned no approval identity")
	}
	// Return control to the caller while a human independently reviews the exact request.
	if approval.Status != "approved" && approval.Status != "completed" {
		return &ApprovalRequired{ID: approval.ID, Status: approval.Status}
	}
	return c.ExecuteApproval(ctx, approval.ID, output)
}

// ExecuteApproval resumes an existing approved request; it cannot approve or replace its retained input.
// output is normally *Run, or *DeploymentExecution when executing a deployment plan.
func (c *Client) ExecuteApproval(ctx context.Context, id string, output any) error {
	return c.request(ctx, "POST", "/v1/approvals/"+url.PathEscape(id)+"/execute", map[string]any{}, output)
}

// DeploymentPlan is the exact reviewed controller plan needed to apply a workflow graph.
type DeploymentPlan struct {
	ID          string `json:"id"`
	Fingerprint string `json:"fingerprint"`
}

// Planning is an actor-owned durable preparation receipt; the plan appears after preparation completes.
type Planning struct {
	ID     string          `json:"id"`
	Status string          `json:"status"`
	Plan   *DeploymentPlan `json:"plan,omitempty"`
}

// DeploymentExecution links deployment observation to the same workflow history API as application runs.
type DeploymentExecution struct {
	ID            string `json:"id"`
	Status        string `json:"status"`
	WorkflowRunID string `json:"workflowRunId,omitempty"`
}

// PlanDeployment submits a Hostlier project containing a built DeploymentSpec for inert preparation.
func (c *Client) PlanDeployment(ctx context.Context, requestID string, project any) (Planning, error) {
	var result Planning
	// Preparation retries retain one immutable project intent.
	if requestID == "" {
		return result, errors.New("deployment request ID is required")
	}
	err := c.request(ctx, "POST", "/v1/planning", map[string]any{"requestId": requestID, "request": map[string]any{"spec": project}}, &result)
	return result, err
}

// PlanningStatus observes the original preparation without repeating package planning.
func (c *Client) PlanningStatus(ctx context.Context, id string) (Planning, error) {
	var result Planning
	err := c.request(ctx, "GET", "/v1/planning/"+url.PathEscape(id), nil, &result)
	return result, err
}

// ApplyDeployment requests approval of the exact returned plan; the SDK never grants that approval itself.
func (c *Client) ApplyDeployment(ctx context.Context, plan DeploymentPlan) (DeploymentExecution, error) {
	var result DeploymentExecution
	// Both pieces of the reviewed identity are mandatory for infrastructure changes.
	if plan.ID == "" || plan.Fingerprint == "" {
		return result, errors.New("reviewed deployment plan and fingerprint required")
	}
	err := c.mutate(ctx, "/v1/plans/"+url.PathEscape(plan.ID)+"/apply", map[string]any{"approved": true, "fingerprint": plan.Fingerprint}, &result)
	return result, err
}

// DeploymentStatus observes the operation and exposes its common workflow journal identity.
func (c *Client) DeploymentStatus(ctx context.Context, id string) (DeploymentExecution, error) {
	var result DeploymentExecution
	err := c.request(ctx, "GET", "/v1/operations/"+url.PathEscape(id), nil, &result)
	return result, err
}

// UnmarshalJSON accepts both the initial operationId receipt and subsequent operation status views.
func (d *DeploymentExecution) UnmarshalJSON(data []byte) error {
	// The wire form deliberately avoids invoking this decoder recursively.
	type wire DeploymentExecution
	var value struct {
		wire
		OperationID string `json:"operationId"`
	}
	// Invalid acceptance data must not become a successful empty operation identity.
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	*d = DeploymentExecution(value.wire)
	// Acceptance publishes operationId before the status endpoint returns the full operation.
	if d.ID == "" {
		d.ID = value.OperationID
	}
	return nil
}
