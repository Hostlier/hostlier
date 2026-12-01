package controller

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"hostlier/internal/model"
	"hostlier/internal/workflowrun"
)

const (
	workflowCronHistoryLimit = 20
	workflowCronCatchup      = 5 * time.Minute
	workflowCronMaxSleep     = time.Minute
)

// startWorkflowCronScheduler runs a durable scheduler that wakes when the next workflow cron is due.
func (c *Controller) startWorkflowCronScheduler() {
	c.workflowCronWake = make(chan struct{}, 1)
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		var timer *time.Timer
		defer func() {
			if timer != nil {
				timer.Stop()
			}
		}()
		for {
			wait, armed := c.tickWorkflowCrons(c.opts.Now())
			var timerCh <-chan time.Time
			if armed {
				if timer == nil {
					timer = time.NewTimer(wait)
				} else {
					timer.Reset(wait)
				}
				timerCh = timer.C
			} else if timer != nil {
				timer.Stop()
			}
			select {
			case <-c.ctx.Done():
				return
			case <-timerCh:
			case <-c.workflowCronWake:
			}
		}
	}()
}

// wakeWorkflowCrons prompts the schedule loop after a registration or resume without blocking.
func (c *Controller) wakeWorkflowCrons() {
	if c.workflowCronWake == nil {
		return
	}
	select {
	case c.workflowCronWake <- struct{}{}:
	default:
	}
}

// nextCronTime computes the next scheduled tick after ref in the named timezone.
func nextCronTime(expr, tz string, ref time.Time) (int64, error) {
	parsed, err := cron.ParseStandard(expr)
	if err != nil {
		return 0, model.Err("INVALID_CONFIG", "Invalid cron schedule")
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return 0, model.Err("INVALID_CONFIG", "Invalid cron timezone")
	}
	return parsed.Next(ref.In(loc)).UnixMilli(), nil
}

// pinWorkflowCronSpec pins every referenced workflow package digest against controller inventory.
func (c *Controller) pinWorkflowCronSpec(spec model.Project) (model.Project, error) {
	if !model.HasWorkflowCron(spec) {
		return spec, nil
	}
	digests, err := c.installedWorkflowDigests()
	if err != nil {
		return spec, err
	}
	if wf := model.CronWorkflowTarget(spec); wf != nil {
		return pinStandaloneWorkflowCron(spec, wf, digests)
	}
	return pinServiceWorkflowCrons(spec, digests)
}

func (c *Controller) installedWorkflowDigests() (map[string]string, error) {
	if c.workflowRuns == nil {
		return nil, model.Err("CONTROLLER_MODE", "Workflow cron jobs require the K3s workflow runtime")
	}
	installed, err := c.packageRunner().Installed()
	if err != nil {
		return nil, err
	}
	digests := make(map[string]string, len(installed))
	for _, pkg := range installed {
		digests[pkg.Name] = pkg.Digest
	}
	return digests, nil
}

func pinCronWorkflowDigest(w *model.CronWorkflow, digests map[string]string) (*model.CronWorkflow, error) {
	digest, ok := digests[w.Package]
	if !ok {
		return nil, model.Err("PACKAGE_NOT_FOUND", "Install workflow package "+w.Package+" on the controller first")
	}
	if w.Digest != "" && w.Digest != digest {
		return nil, model.Err("STALE_PLAN", "Installed workflow package "+w.Package+" digest does not match requested digest")
	}
	pinned := *w
	pinned.Digest = digest
	return &pinned, nil
}

func pinStandaloneWorkflowCron(spec model.Project, wf *model.CronWorkflow, digests map[string]string) (model.Project, error) {
	pinned, err := pinCronWorkflowDigest(wf, digests)
	if err != nil {
		return spec, err
	}
	source := *spec.Source
	source.Workflow = pinned
	spec.Source = &source
	return spec, nil
}

func pinServiceWorkflowCrons(spec model.Project, digests map[string]string) (model.Project, error) {
	if len(spec.Cron) == 0 {
		return spec, nil
	}
	cloned := make(map[string]model.CronSchedule, len(spec.Cron))
	for name, job := range spec.Cron {
		if job.Workflow != nil {
			pinned, err := pinCronWorkflowDigest(job.Workflow, digests)
			if err != nil {
				return spec, err
			}
			job.Workflow = pinned
		}
		cloned[name] = job
	}
	spec.Cron = cloned
	return spec, nil
}

// upsertWorkflowCron registers or updates one durable workflow- or HTTP-backed cron schedule while keeping pause state and history.
func (c *Controller) upsertWorkflowCron(target, app, job, owner, revision string, spec model.Project, secretRefs map[string]SecretRef) (workflowrun.Schedule, error) {
	schedule, err := c.buildControllerCronSchedule(target, app, job, owner, revision, spec, secretRefs)
	if err != nil {
		return workflowrun.Schedule{}, err
	}
	c.workflowCronMu.Lock()
	defer c.workflowCronMu.Unlock()
	if err := c.mergeExistingScheduleState(&schedule); err != nil {
		return workflowrun.Schedule{}, err
	}
	if err := c.store.SaveWorkflowSchedule(schedule); err != nil {
		return workflowrun.Schedule{}, err
	}
	c.wakeWorkflowCrons()
	return schedule, nil
}

func (c *Controller) buildControllerCronSchedule(target, app, job, owner, revision string, spec model.Project, secretRefs map[string]SecretRef) (workflowrun.Schedule, error) {
	wf, httpTarget := model.CronWorkflowTarget(spec), model.CronHTTPTarget(spec)
	if wf == nil && httpTarget == nil {
		return workflowrun.Schedule{}, model.Err("INVALID_CONFIG", "Missing workflow or HTTP target for cron schedule")
	}
	if wf != nil && c.workflowRuns == nil {
		return workflowrun.Schedule{}, model.Err("CONTROLLER_MODE", "Workflow cron jobs require the K3s workflow runtime")
	}
	nextAt, err := nextCronTime(spec.Schedule, spec.TimeZone, c.opts.Now())
	if err != nil {
		return workflowrun.Schedule{}, err
	}
	schedule := workflowrun.Schedule{
		Target: target, App: app, Job: job, Owner: owner, Revision: revision,
		Schedule: spec.Schedule, TimeZone: spec.TimeZone, NextRunAt: nextAt,
	}
	if httpTarget != nil {
		applyHTTPCronSchedule(&schedule, httpTarget, secretRefs)
		return schedule, nil
	}
	return applyWorkflowCronSchedule(schedule, wf, spec.Resources)
}

func applyHTTPCronSchedule(schedule *workflowrun.Schedule, httpTarget *model.CronHTTP, secretRefs map[string]SecretRef) {
	schedule.Driver = "http"
	schedule.HTTP = &workflowrun.ScheduleHTTP{
		Method: httpTarget.Method, URL: httpTarget.URL,
		Headers: maps.Clone(httpTarget.Headers), Body: httpTarget.Body, TimeoutSeconds: httpTarget.TimeoutSeconds,
	}
	if len(secretRefs) == 0 {
		return
	}
	schedule.SecretRefs = make(map[string]workflowrun.ScheduleSecretRef, len(secretRefs))
	for k, ref := range secretRefs {
		schedule.SecretRefs[k] = workflowrun.ScheduleSecretRef{Name: ref.Name, Revision: ref.Revision}
	}
}

func applyWorkflowCronSchedule(schedule workflowrun.Schedule, wf *model.CronWorkflow, limits *model.Limits) (workflowrun.Schedule, error) {
	inputData, err := workflowCronInputJSON(wf.Input)
	if err != nil {
		return workflowrun.Schedule{}, err
	}
	schedule.Driver = "workflow"
	schedule.Package, schedule.Digest = wf.Package, wf.Digest
	schedule.Input, schedule.TimeoutSeconds = inputData, wf.TimeoutSeconds
	if limits != nil {
		schedule.CPU, schedule.Memory = limits.CPU, limits.Memory
	}
	return schedule, nil
}

func (c *Controller) mergeExistingScheduleState(schedule *workflowrun.Schedule) error {
	existing, err := c.store.GetWorkflowSchedule(schedule.Target)
	if errors.Is(err, workflowrun.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	schedule.Paused = existing.Paused
	schedule.LastRunAt = existing.LastRunAt
	schedule.LastRunID = existing.LastRunID
	schedule.RecentRuns = existing.RecentRuns
	return nil
}

// workflowCronInputJSON canonicalizes the approved workflow input payload.
func workflowCronInputJSON(value any) (json.RawMessage, error) {
	if value == nil {
		return json.RawMessage(`{}`), nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, model.Err("INVALID_CONFIG", "Invalid workflow input JSON")
	}
	return data, nil
}

// reconcileServiceWorkflowCrons upserts declared workflow and HTTP jobs and removes obsolete service controller schedules.
func (c *Controller) reconcileServiceWorkflowCrons(spec model.Project, owner, revision string, secretRefs map[string]SecretRef) error {
	if err := c.deleteObsoleteServiceControllerCrons(spec); err != nil {
		return err
	}
	for _, job := range slices.Sorted(maps.Keys(spec.Cron)) {
		entry := spec.Cron[job]
		if entry.Workflow == nil && entry.HTTP == nil {
			continue
		}
		target := cronTarget(spec.Name, job)
		if _, err := c.upsertWorkflowCron(target, spec.Name, job, owner, revision, model.ServiceCronProject(spec, entry), secretRefs); err != nil {
			return err
		}
	}
	return nil
}

func (c *Controller) deleteObsoleteServiceControllerCrons(spec model.Project) error {
	existing, err := c.store.ListWorkflowSchedules()
	if err != nil {
		return err
	}
	deleted := false
	for _, schedule := range existing {
		if !isObsoleteServiceControllerCron(spec, schedule) {
			continue
		}
		c.workflowCronMu.Lock()
		delErr := c.store.DeleteWorkflowSchedule(schedule.Target)
		c.workflowCronMu.Unlock()
		if delErr != nil {
			return delErr
		}
		deleted = true
	}
	if deleted {
		c.wakeWorkflowCrons()
	}
	return nil
}

func isObsoleteServiceControllerCron(spec model.Project, schedule workflowrun.Schedule) bool {
	if schedule.App != spec.Name || schedule.Job == "" {
		return false
	}
	desired, ok := spec.Cron[schedule.Job]
	return !ok || (desired.Workflow == nil && desired.HTTP == nil)
}

// hasServiceWorkflowCrons reports whether any durable service-attached controller schedules remain persisted.
func (c *Controller) hasServiceWorkflowCrons(app string) bool {
	schedules, err := c.store.ListWorkflowSchedules()
	if err != nil {
		return false
	}
	for _, schedule := range schedules {
		if schedule.App == app && schedule.Job != "" {
			return true
		}
	}
	return false
}

// isWorkflowCronTarget checks whether a cron target is backed by a controller-managed schedule (workflow or HTTP).
func (c *Controller) isWorkflowCronTarget(appName, job string) bool {
	c.mu.Lock()
	app := c.state.Applications[appName]
	spec, ok := cronSpec(app, job)
	c.mu.Unlock()
	if ok && model.IsControllerCron(spec) {
		return true
	}
	_, err := c.store.GetWorkflowSchedule(cronTarget(appName, job))
	return err == nil
}

// workflowCronDetails reads persisted schedule status and timing metadata for a controller cron.
func (c *Controller) workflowCronDetails(target string) (workflowrun.Schedule, string, error) {
	schedule, err := c.store.GetWorkflowSchedule(target)
	if err != nil {
		return workflowrun.Schedule{}, "", model.Err("NOT_FOUND", "Workflow cron schedule not found")
	}
	if schedule.Paused {
		return schedule, "paused", nil
	}
	return schedule, "scheduled", nil
}

// workflowCronStatus reads the persisted pause/scheduled status of a workflow cron.
func (c *Controller) workflowCronStatus(target string) (string, error) {
	_, status, err := c.workflowCronDetails(target)
	return status, err
}

// workflowCronRuns returns bounded recent runs enriched with live durable workflow status.
func (c *Controller) workflowCronRuns(target string) ([]model.CronRun, error) {
	schedule, err := c.store.GetWorkflowSchedule(target)
	if err != nil {
		return nil, model.Err("NOT_FOUND", "Workflow cron schedule not found")
	}
	runs := make([]model.CronRun, 0, len(schedule.RecentRuns))
	for _, rec := range schedule.RecentRuns {
		item := model.CronRun{
			ID:          rec.ID,
			Status:      "pending",
			Trigger:     rec.Trigger,
			CreatedAt:   rec.CreatedAt,
			ScheduledAt: rec.ScheduledAt,
		}
		if run, err := c.store.GetWorkflowRun(rec.ID); err == nil {
			item.Status, item.FinishedAt = mapWorkflowRunCronStatus(run)
		}
		runs = append(runs, item)
	}
	return runs, nil
}

// mapWorkflowRunCronStatus normalizes durable workflow states onto the shared CronRun status contract.
func mapWorkflowRunCronStatus(run workflowrun.Run) (string, string) {
	switch run.Status {
	case "queued":
		return "pending", ""
	case "running", "cleanup":
		return "running", ""
	case "succeeded":
		return "succeeded", time.UnixMilli(run.UpdatedAt).UTC().Format(time.RFC3339)
	default:
		return "failed", time.UnixMilli(run.UpdatedAt).UTC().Format(time.RFC3339)
	}
}

// workflowCronAction applies pause, resume, manual run, or delete to a workflow-backed cron schedule.
func (c *Controller) workflowCronAction(op *Operation) (string, error) {
	target := cronTarget(op.Name, op.CronJob)
	c.workflowCronMu.Lock()
	defer c.workflowCronMu.Unlock()
	if op.Action == "delete" {
		if err := c.store.DeleteWorkflowSchedule(target); err != nil {
			return "", err
		}
		c.wakeWorkflowCrons()
		return "", nil
	}
	schedule, err := c.store.GetWorkflowSchedule(target)
	if err != nil {
		return "", model.Err("NOT_FOUND", "Workflow cron schedule not found")
	}
	switch op.Action {
	case "pause":
		schedule.Paused = true
		if err := c.store.SaveWorkflowSchedule(schedule); err != nil {
			return "", err
		}
		c.wakeWorkflowCrons()
		return "", nil
	case "resume":
		return "", c.resumeWorkflowCronSchedule(schedule)
	case "run":
		return c.runWorkflowCronScheduleNow(op, schedule)
	default:
		return "", model.Err("INVALID_ACTION", "Choose pause, resume, run or delete")
	}
}

func (c *Controller) resumeWorkflowCronSchedule(schedule workflowrun.Schedule) error {
	schedule.Paused = false
	nextAt, err := nextCronTime(schedule.Schedule, schedule.TimeZone, c.opts.Now())
	if err != nil {
		return err
	}
	schedule.NextRunAt = nextAt
	if err := c.store.SaveWorkflowSchedule(schedule); err != nil {
		return err
	}
	c.wakeWorkflowCrons()
	return nil
}

func (c *Controller) runWorkflowCronScheduleNow(op *Operation, schedule workflowrun.Schedule) (string, error) {
	owner := op.Actor
	if owner == "" {
		owner = schedule.Owner
	}
	run, err := c.launchScheduledRun(schedule, owner, "cron-manual-"+op.ID)
	if err != nil {
		return "", err
	}
	now := c.opts.Now().UTC()
	schedule.LastRunAt = now.UnixMilli()
	schedule.LastRunID = run.ID
	schedule.RecentRuns = appendWorkflowScheduleRun(schedule.RecentRuns, workflowrun.ScheduleRun{
		ID:        run.ID,
		Trigger:   "manual",
		CreatedAt: now.Format(time.RFC3339),
	})
	return run.ID, c.store.SaveWorkflowSchedule(schedule)
}

// launchScheduledRun starts a durable workflow run using either the HTTP driver or the pod workflow engine.
func (c *Controller) launchScheduledRun(schedule workflowrun.Schedule, owner, reqID string) (workflowrun.Run, error) {
	if schedule.Driver == "http" || schedule.HTTP != nil {
		return c.startHTTPCronRun(schedule, owner, reqID)
	}
	if c.workflowRuns == nil {
		return workflowrun.Run{}, model.Err("CONTROLLER_MODE", "Workflow cron jobs require the K3s workflow runtime")
	}
	req := workflowrun.Start{
		RequestID: reqID,
		Package:   schedule.Package,
		Digest:    schedule.Digest,
		Input:     schedule.Input,
		CPU:       schedule.CPU,
		Memory:    schedule.Memory,
		Timeout:   schedule.TimeoutSeconds,
	}
	run, err := c.workflowRuns.Start(c.ctx, owner, req)
	if err != nil {
		return workflowrun.Run{}, model.Err("WORKFLOW_START", err.Error())
	}
	return run, nil
}

// tickWorkflowCrons fires due unpaused schedules with overlap protection and deterministic request IDs.
// It returns the delay until the next wake-up and whether a timer should be armed.
func (c *Controller) tickWorkflowCrons(now time.Time) (time.Duration, bool) {
	c.workflowCronMu.Lock()
	defer c.workflowCronMu.Unlock()
	schedules, err := c.store.ListWorkflowSchedules()
	if err != nil {
		if c.ctx != nil && c.ctx.Err() != nil {
			return 0, false
		}
		return workflowCronMaxSleep, true
	}
	nowMs := now.UnixMilli()
	var earliestNext int64
	for _, schedule := range schedules {
		if schedule.Paused || schedule.NextRunAt <= 0 {
			continue
		}
		if nowMs >= schedule.NextRunAt {
			tickMs := schedule.NextRunAt
			nextAt, err := nextCronTime(schedule.Schedule, schedule.TimeZone, now)
			if err != nil {
				continue
			}
			schedule.NextRunAt = nextAt
			// Enforce concurrencyPolicy: Forbid and the 5-minute missed-start window.
			if nowMs-tickMs <= workflowCronCatchup.Milliseconds() && !c.workflowCronRunActive(schedule.LastRunID) {
				reqID := fmt.Sprintf("cron-%s-%d", sanitizeCronRequestTarget(schedule.Target), tickMs/1000)
				if run, err := c.launchScheduledRun(schedule, schedule.Owner, reqID); err == nil {
					schedule.LastRunAt = nowMs
					schedule.LastRunID = run.ID
					schedule.RecentRuns = appendWorkflowScheduleRun(schedule.RecentRuns, workflowrun.ScheduleRun{
						ID:          run.ID,
						Trigger:     "scheduled",
						CreatedAt:   now.UTC().Format(time.RFC3339),
						ScheduledAt: time.UnixMilli(tickMs).UTC().Format(time.RFC3339),
					})
				}
			}
			_ = c.store.SaveWorkflowSchedule(schedule)
		}
		if earliestNext == 0 || schedule.NextRunAt < earliestNext {
			earliestNext = schedule.NextRunAt
		}
	}
	if earliestNext == 0 {
		return 0, false
	}
	wait := time.Duration(earliestNext-nowMs) * time.Millisecond
	if wait < 0 {
		wait = 0
	}
	if wait > workflowCronMaxSleep {
		wait = workflowCronMaxSleep
	}
	return wait, true
}

// workflowCronRunActive reports whether the previous scheduled run is still executing or waiting on a timer.
func (c *Controller) workflowCronRunActive(id string) bool {
	if id == "" {
		return false
	}
	run, err := c.store.GetWorkflowRun(id)
	if err != nil {
		return false
	}
	return run.Status == "queued" || run.Status == "running" || run.Status == "cleanup"
}

// sanitizeCronRequestTarget maps "service/job" into the portable request-ID character set.
func sanitizeCronRequestTarget(target string) string {
	safe := strings.ReplaceAll(target, "/", ".")
	if len(safe) > 64 {
		safe = safe[:64]
	}
	return safe
}

// appendWorkflowScheduleRun prepends the newest run while keeping history bounded.
func appendWorkflowScheduleRun(existing []workflowrun.ScheduleRun, entry workflowrun.ScheduleRun) []workflowrun.ScheduleRun {
	updated := make([]workflowrun.ScheduleRun, 0, min(len(existing)+1, workflowCronHistoryLimit))
	updated = append(updated, entry)
	for _, item := range existing {
		if item.ID == entry.ID {
			continue
		}
		updated = append(updated, item)
		if len(updated) >= workflowCronHistoryLimit {
			break
		}
	}
	return updated
}
