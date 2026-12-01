package controller

import (
	"encoding/json"
	"net/http"

	"hostlier/internal/model"
)

// checkCronDeploymentKind prevents an ordinary app from taking over a registered schedule by name.
func (c *Controller) checkCronDeploymentKind(spec model.Project) error {
	if app := c.state.Applications[spec.Name]; app != nil && (spec.Kind == model.CronKind) != (app.Spec.Kind == model.CronKind) {
		return model.Err("APP_KIND", "This name belongs to a different workload kind")
	}
	for _, op := range c.state.Operations {
		if op.Kind == "deploy" && op.Name == spec.Name && op.Status == "interrupted" && (spec.Kind == model.CronKind) != (op.Spec.Kind == model.CronKind) {
			return model.Err("APP_BUSY", "Resolve the interrupted deployment before changing the workload kind")
		}
	}
	return nil
}

func cronPlanChanges(spec model.Project, refs map[string]SecretRef, warnings []string) map[string]any {
	if httpTarget := model.CronHTTPTarget(spec); httpTarget != nil {
		return map[string]any{
			"kind": model.CronKind, "runtime": "controller-workflow", "schedule": spec.Schedule, "timeZone": spec.TimeZone,
			"http": map[string]any{"method": httpTarget.Method, "url": httpTarget.URL, "timeoutSeconds": httpTarget.TimeoutSeconds},
			"secrets": refs, "warnings": warnings, "concurrencyPolicy": "Forbid",
			"runRetention": "Up to 20 recent workflow runs retained on schedule; full workflow history persists in controller journal",
		}
	}
	if wf := model.CronWorkflowTarget(spec); wf != nil {
		return map[string]any{
			"kind": model.CronKind, "runtime": "k3s", "schedule": spec.Schedule, "timeZone": spec.TimeZone,
			"workflow": map[string]any{"package": wf.Package, "digest": wf.Digest, "timeoutSeconds": wf.TimeoutSeconds},
			"warnings": warnings, "resources": spec.Resources, "concurrencyPolicy": "Forbid",
			"runRetention": "Up to 20 recent workflow runs retained on schedule; full workflow history persists in controller journal",
		}
	}
	return map[string]any{
		"kind": model.CronKind, "runtime": "k3s", "schedule": spec.Schedule, "timeZone": spec.TimeZone,
		"image": spec.Image, "command": spec.Command, "args": spec.Args, "secrets": refs, "warnings": warnings,
		"resources": spec.Resources, "concurrencyPolicy": "Forbid",
		"runRetention": "Up to three successful and three failed runs, also expire after 24 hours; mirrored to durable workflow history",
	}
}

func cronReadPath(p []string) bool {
	_, tail, ok := cronEndpoint(p)
	return ok && (len(tail) == 0 || tail[0] == "runs" && (len(tail) == 1 || len(tail) == 3 && tail[2] == "logs"))
}

func cronEndpoint(p []string) (job string, tail []string, ok bool) {
	if len(p) < 4 || p[3] != "cron" {
		return "", nil, false
	}
	tail = p[4:]
	if len(tail) > 0 && tail[0] == "jobs" {
		if len(tail) < 2 || tail[1] == "" {
			return "", nil, false
		}
		return tail[1], tail[2:], true
	}
	return "", tail, true
}

func cronActionPath(p []string) (string, bool) {
	job, tail, ok := cronEndpoint(p)
	return job, ok && len(tail) == 1 && tail[0] == "action"
}

func cronTarget(app, job string) string {
	if job != "" {
		return app + "/" + job
	}
	return app
}

func cronSpec(app *Application, job string) (model.Project, bool) {
	if app == nil || app.Status == "deleted" {
		return model.Project{}, false
	}
	if job == "" {
		return app.Spec, app.Spec.Kind == model.CronKind
	}
	schedule, ok := app.Spec.Cron[job]
	return model.ServiceCronProject(app.Spec, schedule), ok
}

type cronActionRequest struct {
	Action   string `json:"action"`
	Revision string `json:"revision"`
}

func (c *Controller) apiCron(r *http.Request, p []string, app *Application, actor string) (any, error) {
	job, tail, ok := cronEndpoint(p)
	spec, exists := cronSpec(app, job)
	if !ok || !exists {
		return endpointNotFound()
	}
	runtime, err := c.cronBackend(spec)
	if err != nil {
		return nil, err
	}
	if _, action := cronActionPath(p); r.Method == "POST" && action {
		return c.apiCronAction(r, app, job, actor)
	}
	if r.Method != "GET" || !cronReadPath(p) {
		return endpointNotFound()
	}
	return c.apiCronRead(r, app, job, tail, spec, runtime, actor)
}

func (c *Controller) cronBackend(spec model.Project) (model.CronRuntime, error) {
	if model.CronHTTPTarget(spec) != nil {
		return nil, nil
	}
	if model.CronWorkflowTarget(spec) != nil {
		if c.workflowRuns == nil {
			return nil, model.Err("CONTROLLER_MODE", "Workflow cron jobs require the K3s workflow runtime")
		}
		return nil, nil
	}
	runtime, ok := c.opts.Runtime.(model.CronRuntime)
	if !ok {
		return nil, model.Err("CONTROLLER_MODE", "Standalone cron jobs require K3s")
	}
	return runtime, nil
}

func (c *Controller) apiCronAction(r *http.Request, app *Application, job, actor string) (any, error) {
	var input cronActionRequest
	if err := decode(r, &input); err != nil {
		return nil, err
	}
	switch input.Action {
	case "pause", "resume", "run", "delete":
	default:
		return nil, model.Err("INVALID_ACTION", "Choose pause, resume, run or delete")
	}
	if input.Revision == "" || input.Revision != app.Revision {
		return nil, model.Err("STALE_PLAN", "Cron schedule revision changed; request a new action")
	}
	if c.busy(app.Name) {
		return nil, model.Err("APP_BUSY", "Cron schedule has an active operation")
	}
	return c.acceptOperation(&Operation{ID: random(), Kind: "cron-action", Action: input.Action,
		Name: app.Name, SwarmID: app.SwarmID, Actor: actor, Status: "queued", CronRevision: app.Revision, CronJob: job})
}

func (c *Controller) apiCronRead(r *http.Request, app *Application, job string, tail []string, spec model.Project, runtime model.CronRuntime, actor string) (any, error) {
	if len(tail) == 0 {
		return c.apiCronStatus(r, app, job, spec, runtime)
	}
	if len(tail) == 1 {
		return c.apiCronRuns(r, app, job, spec, runtime, actor)
	}
	return c.apiCronLogs(r, app, job, tail[1], spec, runtime)
}

func (c *Controller) apiCronStatus(r *http.Request, app *Application, job string, spec model.Project, runtime model.CronRuntime) (any, error) {
	target, name, swarmID := cronTarget(app.Name, job), app.Name, app.SwarmID
	if model.IsControllerCron(spec) {
		c.mu.Unlock()
		schedule, wfStatus, err := c.workflowCronDetails(target)
		c.mu.Lock()
		if err != nil {
			return nil, err
		}
		reply := cronStatus(target, wfStatus, app.Revision, spec)
		if schedule.NextRunAt > 0 {
			reply["nextRunAt"] = schedule.NextRunAt
		}
		if schedule.LastRunAt > 0 {
			reply["lastRunAt"] = schedule.LastRunAt
		}
		if schedule.LastRunID != "" {
			reply["lastRunId"] = schedule.LastRunID
		}
		return c.checkedCronReply(name, swarmID, app, reply)
	}
	if job == "" {
		return cronStatus(target, app.Status, app.Revision, spec), nil
	}
	serviceRuntime, ok := runtime.(model.ServiceCronRuntime)
	if !ok {
		return nil, model.Err("CONTROLLER_MODE", "Service cron jobs require K3s")
	}
	c.mu.Unlock()
	status, err := serviceRuntime.ServiceCronStatus(r.Context(), target)
	c.mu.Lock()
	if err != nil {
		return nil, err
	}
	return c.checkedCronReply(name, swarmID, app, cronStatus(target, status, app.Revision, spec))
}

func (c *Controller) apiCronRuns(r *http.Request, app *Application, job string, spec model.Project, runtime model.CronRuntime, actor string) (any, error) {
	target, name, swarmID := cronTarget(app.Name, job), app.Name, app.SwarmID
	c.mu.Unlock()
	var runs []model.CronRun
	var err error
	if model.IsControllerCron(spec) {
		runs, err = c.workflowCronRuns(target)
	} else {
		runs, err = runtime.CronRuns(r.Context(), target)
		if err == nil {
			c.syncContainerCronRuns(name, job, actor, runs)
		}
	}
	c.mu.Lock()
	if err != nil {
		return nil, err
	}
	return c.checkedCronReply(name, swarmID, app, map[string]any{"runs": runs})
}

func (c *Controller) apiCronLogs(r *http.Request, app *Application, job, runID string, spec model.Project, runtime model.CronRuntime) (any, error) {
	if model.CronHTTPTarget(spec) != nil {
		c.mu.Unlock()
		text, err := c.httpCronRunLogs(runID)
		c.mu.Lock()
		if err != nil {
			return nil, err
		}
		return map[string]string{"text": text}, nil
	}
	if model.CronWorkflowTarget(spec) != nil {
		return nil, model.Err("WORKFLOW_LOGS", "Workflow cron runs use durable history; run hostlier workflow status or workflow history for "+runID)
	}
	r, err := logTailRequest(r)
	if err != nil {
		return nil, err
	}
	target, name, swarmID := cronTarget(app.Name, job), app.Name, app.SwarmID
	c.mu.Unlock()
	raw, err := runtime.CronLogs(r.Context(), target, runID, model.LogTail(r.Context()))
	c.mu.Lock()
	if err != nil {
		return nil, err
	}
	return c.checkedCronReply(name, swarmID, app, map[string]string{"text": boundedLogTail(c.redactResource(c.redact(raw)), r)})
}

func (c *Controller) checkedCronReply(name, swarmID string, app *Application, reply any) (any, error) {
	if c.state.Applications[name] != app || app.SwarmID != swarmID || app.Status == "deleted" {
		return nil, model.Err("STALE_PLAN", "Cron registration changed during the read")
	}
	return reply, nil
}

func cronStatus(name, status, revision string, spec model.Project) map[string]any {
	out := map[string]any{"name": name, "status": status, "schedule": spec.Schedule, "timeZone": spec.TimeZone, "revision": revision}
	if wf := model.CronWorkflowTarget(spec); wf != nil {
		out["workflow"] = map[string]any{"package": wf.Package, "digest": wf.Digest}
	}
	if h := model.CronHTTPTarget(spec); h != nil {
		out["http"] = map[string]any{"method": h.Method, "url": h.URL}
	}
	return out
}

func (c *Controller) executeCronDeployment(input operationInput) operationResult {
	op := input.operation
	if model.IsControllerCron(op.Spec) {
		schedule, err := c.upsertWorkflowCron(op.Spec.Name, op.Spec.Name, "", op.Actor, op.ID, op.Spec, op.SecretRefs)
		if err != nil {
			return operationResult{err: err}
		}
		status := "scheduled"
		if schedule.Paused {
			status = "paused"
		}
		return operationResult{deployment: model.Deployment{Name: op.Spec.Name, Status: status}}
	}
	runtime, ok := c.opts.Runtime.(model.CronRuntime)
	if !ok {
		return operationResult{err: model.Err("CONTROLLER_MODE", "Standalone cron jobs require K3s")}
	}
	deployment, err := runtime.DeployCron(c.ctx, op.Spec, model.DeployContext{OperationID: op.ID, Secrets: input.secrets, Previous: input.previous})
	return operationResult{deployment: deployment, err: err}
}

func (c *Controller) executeCronAction(op *Operation) (string, error) {
	if c.isWorkflowCronTarget(op.Name, op.CronJob) {
		return c.workflowCronAction(op)
	}
	runtime, ok := c.opts.Runtime.(model.CronRuntime)
	if !ok {
		return "", model.Err("CONTROLLER_MODE", "Standalone cron jobs require K3s")
	}
	return runtime.CronAction(c.ctx, cronTarget(op.Name, op.CronJob), op.Action, op.ID, op.CronRevision)
}

func (c *Controller) recordCronAction(op *Operation, runID string) {
	op.RunID = runID
	// Automatically mirror manual container cron runs into the durable workflow journal.
	if op.Action == "run" && runID != "" {
		app := c.state.Applications[op.Name]
		spec, ok := cronSpec(app, op.CronJob)
		if ok && !model.IsControllerCron(spec) {
			c.recordContainerCronWorkflow(cronTarget(op.Name, op.CronJob), op.Name, op.Actor, model.CronRun{
				ID:        runID,
				Status:    "pending",
				Trigger:   "manual",
				CreatedAt: c.opts.Now().UTC().Format("2006-01-02T15:04:05Z"),
			})
		}
	}
	if op.CronJob != "" {
		return
	}
	if op.Action == "delete" {
		delete(c.state.Applications, op.Name)
		return
	}
	app := c.state.Applications[op.Name]
	if app == nil {
		return
	}
	switch op.Action {
	case "pause":
		app.Status = "paused"
	case "resume":
		app.Status = "scheduled"
	}
}

// cronActionReview includes the revision that supplies the template for a manual run.
func cronActionReview(app *Application, job string, request humanRequest, review map[string]any) (json.RawMessage, error) {
	spec, exists := cronSpec(app, job)
	if !exists {
		return nil, model.Err("NOT_FOUND", "Cron schedule not found")
	}
	var input cronActionRequest
	if err := json.Unmarshal(request.Body, &input); err != nil || input.Revision == "" || input.Revision != app.Revision {
		return nil, model.Err("STALE_PLAN", "Cron schedule revision changed; request a new action")
	}
	review["revision"] = app.Revision
	review["schedule"] = spec.Schedule
	review["timeZone"] = spec.TimeZone
	if wf := model.CronWorkflowTarget(spec); wf != nil {
		review["workflow"] = map[string]any{"package": wf.Package, "digest": wf.Digest}
	} else if h := model.CronHTTPTarget(spec); h != nil {
		review["http"] = map[string]any{"method": h.Method, "url": h.URL}
	} else {
		review["image"] = spec.Image
		review["command"] = spec.Command
		review["args"] = spec.Args
	}
	return json.Marshal(review)
}
