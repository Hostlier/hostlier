package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"hostlier/internal/config"
	"hostlier/internal/model"
)

// ProvisioningJob retains orchestration independently of the submitting SDK.
// Intent and Result are encrypted; receipts expose neither stored ciphertext nor actor identity.
type ProvisioningJob struct {
	ID           string       `json:"id"`
	Actor        string       `json:"actor"`
	RequestID    string       `json:"requestId"`
	IntentHash   string       `json:"intentHash"`
	Intent       string       `json:"intent"`
	Name         string       `json:"name"`
	Action       string       `json:"action"`
	BundleDigest string       `json:"bundleDigest"`
	Status       string       `json:"status"`
	Phase        string       `json:"phase"`
	PlanID       string       `json:"planId,omitempty"`
	ApprovalID   string       `json:"approvalId,omitempty"`
	OperationID  string       `json:"operationId,omitempty"`
	Result       string       `json:"result,omitempty"`
	Error        *model.Error `json:"error,omitempty"`
}

type provisioningRequest struct {
	RequestID    string         `json:"requestId"`
	Action       string         `json:"action"`
	Name         string         `json:"name"`
	BundleDigest string         `json:"bundleDigest"`
	Spec         *model.Project `json:"spec,omitempty"`
	Expected     *model.Project `json:"expected,omitempty"`
}

type provisioningView struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Action       string          `json:"action"`
	BundleDigest string          `json:"bundleDigest"`
	Status       string          `json:"status"`
	Phase        string          `json:"phase"`
	ApprovalID   string          `json:"approvalId,omitempty"`
	OperationID  string          `json:"operationId,omitempty"`
	Application  json.RawMessage `json:"application,omitempty"`
	Error        *model.Error    `json:"error,omitempty"`
}

type provisioningJobKey struct{}

func provisioningID(ctx context.Context) string {
	id, _ := ctx.Value(provisioningJobKey{}).(string)
	return id
}
func provisioningActive(status string) bool {
	return status == "queued" || status == "running" || status == "pending"
}

func (c *Controller) apiProvisioning(r *http.Request, p []string, actor string) (any, error) {
	if r.Method == "POST" && len(p) == 2 {
		return c.acceptProvisioning(r, actor)
	}
	if r.Method == "GET" && len(p) == 3 {
		job := c.state.ProvisioningJobs[p[2]]
		if job == nil || job.Actor != actor {
			return endpointNotFound()
		}
		return c.provisioningView(job)
	}
	return endpointNotFound()
}

func (c *Controller) provisioningView(job *ProvisioningJob) (provisioningView, error) {
	view := provisioningView{ID: job.ID, Name: job.Name, Action: job.Action, BundleDigest: job.BundleDigest, Status: job.Status, Phase: job.Phase, ApprovalID: job.ApprovalID, OperationID: job.OperationID, Error: job.Error}
	if job.Result != "" {
		raw, err := c.store.Decrypt(job.Result)
		if err != nil {
			return view, err
		}
		view.Application = json.RawMessage(raw)
	}
	return view, nil
}

func (c *Controller) acceptProvisioning(r *http.Request, actor string) (any, error) {
	var input provisioningRequest
	if err := decode(r, &input); err != nil {
		return nil, err
	}
	if c.closed {
		return nil, model.Err("UNAVAILABLE", "Controller is stopping")
	}
	if err := validateProvisioningRequest(input); err != nil {
		return nil, err
	}
	requestID := input.RequestID
	input.RequestID = ""
	hash := config.Fingerprint(input)
	input.RequestID = requestID
	for _, job := range c.state.ProvisioningJobs {
		if job.Actor == actor && job.RequestID == requestID {
			if job.IntentHash != hash {
				return nil, model.Err("IDEMPOTENCY_CONFLICT", "Provisioning request identity already used for different intent")
			}
			return c.provisioningView(job)
		}
	}
	if len(c.state.ProvisioningJobs) >= 1000 {
		return nil, model.Err("RATE_LIMITED", "Provisioning job retention capacity reached")
	}
	for _, job := range c.state.ProvisioningJobs {
		if job.Name == input.Name && provisioningActive(job.Status) {
			return nil, model.Err("APP_BUSY", "Application has an unresolved provisioning job")
		}
	}
	if c.busy(input.Name) {
		return nil, model.Err("APP_BUSY", "Application has an active operation")
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	sealed, err := c.store.Encrypt(string(raw))
	if err != nil {
		return nil, err
	}
	job := &ProvisioningJob{ID: random(), Actor: actor, RequestID: requestID, IntentHash: hash, Intent: sealed, Name: input.Name, Action: input.Action, BundleDigest: input.BundleDigest, Status: "queued", Phase: "queued"}
	// Older controllers must not load and discard the durable job journal.
	priorVersion := c.state.Version
	c.state.Version = max(c.state.Version, 6)
	c.state.ProvisioningJobs[job.ID] = job
	if err := c.store.Save(c.state); err != nil {
		delete(c.state.ProvisioningJobs, job.ID)
		c.state.Version = priorVersion
		return nil, err
	}
	c.wg.Add(1)
	go c.runProvisioning(job.ID)
	return c.provisioningView(job)
}

// validateProvisioningRequest rejects ambiguous actions before recording intent.
func validateProvisioningRequest(input provisioningRequest) error {
	if err := required(input.RequestID); err != nil {
		return err
	}
	if !scopeName.MatchString(input.RequestID) || !scopeName.MatchString(input.Name) || len(input.BundleDigest) != 64 || strings.Trim(input.BundleDigest, "0123456789abcdef") != "" {
		return model.Err("INVALID_REQUEST", "A valid request identity, application name and SHA-256 bundle digest are required")
	}
	switch input.Action {
	case "ensure", "upgrade":
		if input.Spec == nil || input.Spec.Name != input.Name {
			return model.Err("INVALID_REQUEST", "The named application specification is required")
		}
		if _, err := validatePlanProject(deploymentPlanRequest{Spec: *input.Spec}); err != nil {
			return err
		}
	case "start", "stop", "delete", "purge":
		if input.Spec != nil {
			return model.Err("INVALID_REQUEST", "Lifecycle jobs cannot replace application configuration")
		}
	default:
		return model.Err("INVALID_ACTION", "Unsupported provisioning job action")
	}
	if input.Action != "ensure" && (input.Expected == nil || input.Expected.Name != input.Name) {
		return model.Err("INVALID_REQUEST", "The exact previously observed specification is required")
	}
	return nil
}

func (c *Controller) provisioningActorLive(actor string) bool {
	if actor == "local" {
		return true
	}
	device := c.state.Clients[actor]
	if device == nil || device.Revoked {
		return false
	}
	return device.DeploymentGrant == "" || c.authorizationLive(c.state.Authorizations[device.DeploymentGrant])
}

func (c *Controller) provisioningInput(job *ProvisioningJob) (provisioningRequest, error) {
	var input provisioningRequest
	raw, err := c.store.Decrypt(job.Intent)
	if err != nil {
		return input, err
	}
	err = json.Unmarshal([]byte(raw), &input)
	return input, err
}

// runProvisioning waits on persisted state changes, never on the SDK connection.
func (c *Controller) runProvisioning(id string) {
	defer c.wg.Done()
	for {
		c.mu.Lock()
		job := c.state.ProvisioningJobs[id]
		if c.closed || job == nil || !provisioningActive(job.Status) {
			c.mu.Unlock()
			return
		}
		before := config.Fingerprint(job)
		wait, err := c.advanceProvisioning(job)
		if err != nil {
			c.failProvisioning(job, err)
		}
		if before == config.Fingerprint(job) {
			// Observation alone does not rewrite state or wake every other job.
		} else if err := c.store.Save(c.state); err != nil {
			// Do not cross another side-effect boundary after a checkpoint failure.
			job.Status, job.Phase = "needs_attention", "checkpoint"
			job.Error = &model.Error{Code: "STATE_WRITE_FAILED", Message: "Provisioning checkpoint failed; inspect before recovery"}
			c.signalJobChange()
			c.mu.Unlock()
			return
		}
		if before != config.Fingerprint(job) {
			c.signalJobChange()
		}
		active := provisioningActive(job.Status)
		if c.jobChange == nil {
			c.jobChange = make(chan struct{})
		}
		changed := c.jobChange
		c.mu.Unlock()
		if !active {
			return
		}
		if wait {
			// Also wake at approval expiry; no controller API polling is needed.
			timer := time.NewTimer(time.Second)
			select {
			case <-c.ctx.Done():
				timer.Stop()
				return
			case <-changed:
				timer.Stop()
			case <-timer.C:
			}
		}
	}
}

// advanceProvisioning advances one checkpoint under the controller state lock.
func (c *Controller) advanceProvisioning(job *ProvisioningJob) (bool, error) {
	if job.OperationID != "" {
		return c.observeProvisioningOperation(job)
	}
	if !c.provisioningActorLive(job.Actor) {
		return false, model.Err("UNAUTHORIZED", "Provisioning credential was revoked or expired")
	}
	input, err := c.provisioningInput(job)
	if err != nil {
		return false, err
	}
	if err := c.checkProvisioningState(job, input); err != nil {
		return false, err
	}
	if job.Status == "succeeded" {
		return false, nil
	}
	switch job.Phase {
	case "queued":
		return false, c.planProvisioning(job, input)
	case "approval":
		return c.authorizeProvisioning(job)
	default:
		return false, model.Err("RECOVERY_REQUIRED", "Uncertain provisioning phase requires inspection")
	}
}

// planProvisioning checkpoints before provider inspection and pins its resulting plan.
func (c *Controller) planProvisioning(job *ProvisioningJob, input provisioningRequest) error {
	if c.busy(job.Name) {
		return model.Err("APP_BUSY", "Application has an active operation")
	}
	if input.Spec != nil {
		job.Status, job.Phase = "running", "planning"
		if err := c.store.Save(c.state); err != nil {
			return err
		}
		c.signalJobChange()
		ctx, cancel := context.WithTimeout(c.ctx, c.opts.PlanningTimeout)
		defer cancel()
		request := provisioningHTTPRequest(ctx, "/v1/plans", deploymentPlanRequest{Spec: *input.Spec})
		generation := c.state.Generation
		value, err := c.makePlan(request, job.Actor)
		if err != nil {
			return err
		}
		if c.closed || generation != c.state.Generation || ctx.Err() != nil {
			return model.Err("STALE_PLAN", "Controller changed during provisioning planning")
		}
		job.PlanID = value.(*Plan).ID
	}
	job.Status, job.Phase = "pending", "approval"
	return nil
}

// authorizeProvisioning uses the existing exact-plan approval and grant checks.
func (c *Controller) authorizeProvisioning(job *ProvisioningJob) (bool, error) {
	if job.PlanID != "" && c.state.Plans[job.PlanID] == nil {
		return false, model.Err("RECOVERY_REQUIRED", "Provisioning plan is unavailable")
	}
	path, body := c.provisioningMutation(job)
	ctx := context.WithValue(c.ctx, provisioningJobKey{}, job.ID)
	if job.Actor == "local" {
		request := provisioningHTTPRequest(ctx, path, body)
		_, err := c.routeAPI(request, strings.Split(strings.Trim(path, "/"), "/"), job.Actor)
		if job.OperationID != "" {
			return false, nil
		}
		return false, err
	}
	if job.ApprovalID == "" {
		return false, c.proposeProvisioning(ctx, job, path, body)
	}
	return c.executeProvisioningApproval(ctx, job)
}

// proposeProvisioning retains the association before an approval can be executed elsewhere.
func (c *Controller) proposeProvisioning(ctx context.Context, job *ProvisioningJob, path string, body any) error {
	raw, _ := json.Marshal(body)
	value, err := c.proposeHumanRequest(provisioningHTTPRequest(ctx, "/v1/approvals", humanRequest{Method: "POST", Path: path, Body: raw}), job.Actor)
	if err != nil {
		return err
	}
	job.ApprovalID = value.(map[string]any)["id"].(string)
	c.state.HumanApprovals[job.ApprovalID].JobID = job.ID
	return nil
}

// executeProvisioningApproval never replays an approval consumed without a linked operation.
func (c *Controller) executeProvisioningApproval(ctx context.Context, job *ProvisioningJob) (bool, error) {
	approval := c.state.HumanApprovals[job.ApprovalID]
	if approval == nil {
		return false, model.Err("RECOVERY_REQUIRED", "Provisioning approval is unavailable")
	}
	if approval.Status == "pending" {
		if approval.ExpiresAt <= c.opts.Now().UnixMilli() {
			return false, model.Err("STALE_PLAN", "Provisioning approval expired")
		}
		return true, nil
	}
	if approval.Status == "rejected" {
		return false, model.Err("APPROVAL_REJECTED", "The owner rejected this provisioning request")
	}
	if approval.Status != "approved" {
		return false, model.Err("RECOVERY_REQUIRED", "Provisioning approval was consumed or declined; inspect its outcome")
	}
	_, err := c.executeHumanRequest(provisioningHTTPRequest(ctx, "/v1/approvals/"+approval.ID+"/execute", map[string]any{}), approval)
	// Once accepted, the operation is authoritative even if its approval reply was lost.
	if job.OperationID != "" {
		return false, nil
	}
	return false, err
}

func provisioningHTTPRequest(ctx context.Context, path string, body any) *http.Request {
	data, _ := json.Marshal(body)
	request, _ := http.NewRequestWithContext(ctx, "POST", path, bytes.NewReader(data))
	return request
}

func (c *Controller) provisioningMutation(job *ProvisioningJob) (string, any) {
	if job.PlanID != "" {
		plan := c.state.Plans[job.PlanID]
		return "/v1/plans/" + plan.ID + "/apply", approvalRequest{Approved: true, Fingerprint: plan.Fingerprint, RequestID: job.ID}
	}
	action := job.Action
	if action == "purge" {
		action = "delete"
	}
	return "/v1/apps/" + job.Name + "/action", actionRequest{Action: action, Purge: job.Action == "purge"}
}

func (c *Controller) checkProvisioningState(job *ProvisioningJob, input provisioningRequest) error {
	app := c.state.Applications[job.Name]
	if job.Action == "ensure" {
		if input.Expected != nil {
			if app == nil || input.Expected.Name != job.Name || config.Fingerprint(app.Spec) != config.Fingerprint(*input.Expected) {
				return model.Err("CONFIG_CHANGED", "Existing instance no longer matches the retained create intent")
			}
			return c.completeProvisioning(job, app)
		}
		if app == nil {
			for _, previous := range c.state.ProvisioningJobs {
				if previous.Name == job.Name && previous.Action == "purge" && previous.Status == "succeeded" {
					return model.Err("CONFIG_CHANGED", "This instance identity was retired by a purge")
				}
			}
			return nil
		}
		// Only an identical successful controller-owned creation can be adopted.
		for _, previous := range c.state.ProvisioningJobs {
			if previous.ID == job.ID || previous.Actor != job.Actor || previous.Action != "ensure" || previous.IntentHash != job.IntentHash || previous.Status != "succeeded" {
				continue
			}
			view, err := c.provisioningView(previous)
			if err != nil {
				return err
			}
			var saved struct {
				Spec model.Project `json:"spec"`
			}
			if json.Unmarshal(view.Application, &saved) == nil && config.Fingerprint(saved.Spec) == config.Fingerprint(app.Spec) {
				return c.completeProvisioning(job, app)
			}
		}
		return model.Err("CONFIG_CHANGED", "Ensure cannot adopt or overwrite an existing application")
	}
	if app == nil || input.Expected == nil || config.Fingerprint(app.Spec) != config.Fingerprint(*input.Expected) {
		return model.Err("CONFIG_CHANGED", "Application no longer matches the submitted expected specification")
	}
	return nil
}

func (c *Controller) observeProvisioningOperation(job *ProvisioningJob) (bool, error) {
	op := c.state.Operations[job.OperationID]
	if op == nil || op.JobID != job.ID || op.Actor != job.Actor || op.Name != job.Name {
		return false, model.Err("RECOVERY_REQUIRED", "Provisioning operation identity is unavailable")
	}
	switch op.Status {
	case "queued", "running":
		job.Status, job.Phase = "running", "execution"
		return true, nil
	case "succeeded":
		app := c.state.Applications[job.Name]
		if job.Action == "purge" {
			if app != nil {
				return false, model.Err("CONFIG_CHANGED", "Purged application still exists")
			}
		} else if app == nil || (op.Kind == "deploy" && app.Revision != op.ID) {
			return false, model.Err("CONFIG_CHANGED", "Application changed after the provisioning operation")
		}
		if job.Action != "purge" && op.Kind == "action" {
			input, err := c.provisioningInput(job)
			if err != nil {
				return false, err
			}
			if err := c.checkProvisioningState(job, input); err != nil {
				return false, err
			}
		}
		return false, c.completeProvisioning(job, app)
	case "interrupted", "needs_attention":
		return false, model.Err("RECOVERY_REQUIRED", "Operation was interrupted; inspect and reconcile its effects before retrying")
	default:
		if op.Error != nil {
			return false, op.Error
		}
		return false, model.Err("OPERATION_FAILED", "Provisioning operation did not succeed")
	}
}

func (c *Controller) completeProvisioning(job *ProvisioningJob, app *Application) error {
	if app != nil {
		raw, err := json.Marshal(map[string]any{"name": app.Name, "status": app.Status, "url": app.URL, "spec": app.Spec})
		if err != nil {
			return err
		}
		job.Result, err = c.store.Encrypt(string(raw))
		if err != nil {
			return err
		}
	}
	job.Status, job.Phase, job.Error = "succeeded", "completed", nil
	return nil
}

func (c *Controller) failProvisioning(job *ProvisioningJob, err error) {
	job.Status = "failed"
	job.Error = &model.Error{Code: "PROVISIONING_FAILED", Message: "Provisioning failed; inspect the job before submitting new intent"}
	var safe *model.Error
	if errors.As(err, &safe) {
		job.Error = safe
	}
	if job.Error.Code == "RECOVERY_REQUIRED" || job.Error.Code == "STATE_WRITE_FAILED" || job.OperationID != "" && job.Error.Code == "CONFIG_CHANGED" || c.closed {
		job.Status = "needs_attention"
	}
}

// initializeProvisioning recovers checkpoints without replaying uncertain mutations.
func (c *Controller) initializeProvisioning() {
	if c.state.ProvisioningJobs == nil {
		c.state.ProvisioningJobs = map[string]*ProvisioningJob{}
	}
	for _, job := range c.state.ProvisioningJobs {
		if provisioningActive(job.Status) && job.Phase == "planning" && job.OperationID == "" {
			c.failProvisioning(job, model.Err("RECOVERY_REQUIRED", "Planning was interrupted; inspect prepared workflow state"))
		}
	}
}

func (c *Controller) startProvisioning() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, job := range c.state.ProvisioningJobs {
		if !provisioningActive(job.Status) {
			continue
		}
		// A queued operation never crossed the persisted running boundary.
		if op := c.state.Operations[job.OperationID]; op != nil && op.JobID == job.ID && op.Status == "queued" {
			c.enqueue(op.ID)
		}
		c.wg.Add(1)
		go c.runProvisioning(job.ID)
	}
}
