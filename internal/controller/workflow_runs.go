package controller

import (
	"encoding/json"
	"net/http"
	"strconv"

	"hostlier/internal/config"
	"hostlier/internal/model"
	"hostlier/internal/workflowrun"
)

// hasWorkflowRunGrant reports whether actor holds a live action grant with workflows.run.
func (c *Controller) hasWorkflowRunGrant(actor string) bool {
	for _, g := range c.state.Authorizations {
		if g.Device == actor && g.Host == "local" && g.Scope == "actions" && c.authorizationLive(g) && containsName(g.Actions, model.WorkflowsRun) {
			return true
		}
	}
	return false
}

// startWorkflowRuns adds a bounded durable executor only to runtimes supporting private pods.
func (c *Controller) startWorkflowRuns() error {
	// Controller-managed cron workflows (e.g. HTTP crons) run on all non-memory controllers.
	if c.opts.Runtime.Name() != "memory" {
		c.startWorkflowCronScheduler()
	}
	backend, ok := c.opts.Runtime.(model.WorkflowRuntime)
	// Docker, memory and control-plane-only controllers cannot silently run user code on the host.
	if !ok {
		return nil
	}
	concurrency := c.opts.WorkflowConcurrency
	// Default concurrency bounds both process attachments and active pod resources.
	if concurrency == 0 {
		concurrency = 4
	}
	executor := &workflowPodExecutor{root: c.opts.StateDir, packages: c.packageRunner(), runtime: backend}
	// Recover an interrupted admission before the scheduler can accept new pinned code.
	if err := executor.reconcilePins(c.store); err != nil {
		return err
	}
	engine, err := workflowrun.New(c.ctx, c.store, executor, concurrency)
	// Recovery must succeed before enabling the management API.
	if err != nil {
		return err
	}
	c.workflowRuns = engine
	c.wg.Add(1)
	// Controller shutdown joins pod cleanup before closing the shared database.
	go func() { defer c.wg.Done(); <-c.ctx.Done(); engine.Close() }()
	return nil
}

// controllerWorkflowsIdle prevents maintenance from replacing a runtime while it owns workflow pods.
func (c *Controller) controllerWorkflowsIdle() error {
	runs, err := c.store.WorkflowRuns("", true, 1)
	// Failed reads cannot prove that no private runtime resources are in use.
	if err != nil {
		return err
	}
	// Failed runs already released pods and may retain only immutable recovery code.
	if len(runs) != 0 {
		return model.Err("CONTROLLER_BUSY", "Finish or cancel active workflows before controller maintenance")
	}
	return nil
}

// apiWorkflowRuns exposes both execution drivers through one authorized management and history boundary.
func (c *Controller) apiWorkflowRuns(r *http.Request, p []string, actor string) (any, error) {
	// Existing administrator authorization and explicit workflows.run grants are admitted.
	if err := c.maintenanceAdministrator(actor); err != nil && !c.hasWorkflowRunGrant(actor) {
		return nil, err
	}
	// Collection routes share actor-scoped inventory and admission logic.
	if len(p) == 2 {
		return c.workflowRunCollection(r, actor)
	}
	// Reject unknown path shapes before looking up execution data.
	if len(p) < 3 || len(p) > 4 {
		return endpointNotFound()
	}
	run, err := c.store.GetWorkflowRun(p[2])
	// Missing or unreadable runs cannot disclose retained history.
	if err != nil {
		return nil, model.Err("NOT_FOUND", "Workflow run not found")
	}
	// Remote administration does not imply access to another caller's private input.
	if actor != "local" && actor != run.Owner {
		return nil, model.Err("SCOPE_DENIED", "Workflow belongs to another controller identity")
	}
	// Read-only operations do not change execution authority.
	if r.Method == "GET" {
		return c.workflowRunRead(r, p, run)
	}
	return c.workflowRunChange(r, p, run)
}

// workflowRunChange accepts only empty lifecycle requests after ownership has been checked.
func (c *Controller) workflowRunChange(r *http.Request, p []string, run workflowrun.Run) (any, error) {
	// No arbitrary subresource can be mutated through the workflow API.
	if len(p) != 4 || r.Method != "POST" {
		return endpointNotFound()
	}
	// Lifecycle changes accept no replacement inputs or executable identity.
	if err := emptyBody(r); err != nil {
		return nil, err
	}
	// Deployment resources require their existing reviewed inspection/reconciliation path.
	if run.ExecutionKind() != workflowrun.Application {
		return nil, model.Err("WORKFLOW_RECONCILIATION_REQUIRED", "Use deployment workflow inspect and reconcile")
	}
	// The private-pod execution boundary cannot fall back to a host process.
	if c.workflowRuns == nil {
		return nil, model.Err("UNSUPPORTED_RUNTIME", "Application workflows require the k3s private-pod runtime")
	}
	run, err := c.workflowRuns.Change(run.ID, p[3])
	// Report an invalid transition without rewriting the retained receipt.
	if err != nil {
		return nil, model.Err("WORKFLOW_CONFLICT", err.Error())
	}
	return run.Public(), nil
}

// workflowRunCollection exposes actor-scoped metadata and exactly approved creation.
func (c *Controller) workflowRunCollection(r *http.Request, actor string) (any, error) {
	// Inventory never publishes activity data or checkpoints.
	if r.Method == "GET" {
		runs, err := c.store.WorkflowRuns("", false, 1000)
		views := []workflowrun.View{}
		// Filter inventory before returning metadata to a remote identity.
		for _, run := range runs {
			// The protected local listener may inspect all controller-owned runs.
			if actor == "local" || actor == run.Owner {
				views = append(views, run.Public())
			}
		}
		return views, err
	}
	// Only explicit creation requests may mutate the collection.
	if r.Method != "POST" {
		return endpointNotFound()
	}
	// Only the private-pod driver can admit application executables.
	if c.workflowRuns == nil {
		return nil, model.Err("UNSUPPORTED_RUNTIME", "Application workflows require the k3s private-pod runtime")
	}
	var input workflowrun.Start
	// Decode the bounded immutable request before package preparation.
	if err := decode(r, &input); err != nil {
		return nil, err
	}
	run, err := c.workflowRuns.Start(r.Context(), actor, input)
	// Failed admission must not produce a successful run receipt.
	if err != nil {
		return nil, model.Err("WORKFLOW_START", err.Error())
	}
	return run.Public(), nil
}

// workflowRunRead pages protected history independently of the public run receipt.
func (c *Controller) workflowRunRead(r *http.Request, p []string, run workflowrun.Run) (any, error) {
	// The base run resource exposes metadata only.
	if len(p) == 3 {
		return run.Public(), nil
	}
	// A result read deliberately releases private output only after durable successful cleanup.
	if p[3] == "result" {
		// Failure and in-progress receipts disclose no output.
		if run.Status != "succeeded" {
			return nil, model.Err("WORKFLOW_CONFLICT", "Workflow has no successful result")
		} // Failure and in-progress receipts disclose no output.
		return run.Result, nil
	}
	// History is the only supported private-data subresource.
	if p[3] != "history" {
		return endpointNotFound()
	}
	after := int64(0)
	// Cursor validation prevents malformed requests from becoming unbounded scans.
	if value := r.URL.Query().Get("after"); value != "" {
		var err error
		after, err = strconv.ParseInt(value, 10, 64)
		// Negative or malformed cursors cannot broaden the history read.
		if err != nil || after < 0 {
			return nil, model.Err("INVALID_REQUEST", "Invalid history cursor")
		}
	}
	return workflowrun.HistoryPage(c.store, run, after)
}

// humanWorkflowReview makes the exact code digest and private input binding visible before execution.
func (c *Controller) humanWorkflowReview(request humanRequest, review map[string]any) (json.RawMessage, error) {
	var input workflowrun.Start
	// Invalid requests cannot produce a misleading human approval review.
	if err := json.Unmarshal(request.Body, &input); err != nil {
		return nil, model.Err("INVALID_REQUEST", "Invalid workflow request")
	}
	review["workflow"] = map[string]any{"package": input.Package, "digest": input.Digest, "requestId": input.RequestID, "cpu": input.CPU, "memory": input.Memory, "timeoutSeconds": input.Timeout, "inputFingerprint": c.store.Authenticate(config.Fingerprint(input.Input))}
	review["warning"] = "Execute this exact installed Go program inside a private pod. Inputs, checkpoints and results are retained in encrypted workflow history."
	return json.Marshal(review)
}
