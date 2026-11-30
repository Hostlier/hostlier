package controller

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"hostlier/internal/model"
	"hostlier/internal/workflowrun"
)

// syncContainerCronRuns mirrors K3s container cron executions into durable workflow_runs records automatically.
func (c *Controller) syncContainerCronRuns(appName, job, owner string, runs []model.CronRun) {
	target := cronTarget(appName, job)
	if owner == "" {
		owner = "local"
	}
	for _, item := range runs {
		if item.ID == "" {
			continue
		}
		c.recordContainerCronWorkflow(target, appName, owner, item)
	}
}

// recordContainerCronWorkflow creates or updates the durable workflow receipt for one container cron run.
func (c *Controller) recordContainerCronWorkflow(target, appName, owner string, item model.CronRun) {
	sum := sha256.Sum256([]byte("cron-container\x00" + target + "\x00" + item.ID))
	id := hex.EncodeToString(sum[:])
	wfStatus, stepStatus, eventKind := mapContainerCronStatus(item.Status)
	payload, _ := json.Marshal(item)

	existing, err := c.store.GetWorkflowRun(id)
	if err == nil {
		if existing.Status == wfStatus {
			return
		}
		step, _ := c.store.WorkflowStep(id, 0)
		if step == nil {
			step = &workflowrun.Step{Index: 0, ID: "run-container", Name: "run-container", Input: payload, Attempt: 1}
		}
		step.Status = stepStatus
		step.Output = payload
		existing.Status = wfStatus
		existing.Result = payload
		_ = workflowrun.Commit(c.store, &existing, step, workflowrun.Event{
			Kind: eventKind, Step: step.ID, Attempt: step.Attempt, Data: payload,
		})
		return
	}
	if !errors.Is(err, workflowrun.ErrNotFound) {
		return
	}
	now := c.opts.Now().UnixMilli()
	run := workflowrun.Run{
		Kind:        workflowrun.CronContainerKind,
		Application: appName,
		ID:          id,
		Owner:       owner,
		Name:        target,
		Version:     "v1",
		Status:      wfStatus,
		Steps:       1,
		Attempt:     1,
		CreatedAt:   now,
		UpdatedAt:   now,
		Result:      payload,
		Request: workflowrun.Start{
			RequestID: item.ID,
			Package:   "container",
			Input:     payload,
		},
	}
	step := &workflowrun.Step{
		Index:   0,
		ID:      "run-container",
		Name:    "run-container",
		Input:   payload,
		Status:  stepStatus,
		Attempt: 1,
		Output:  payload,
	}
	_ = workflowrun.Commit(c.store, &run, step, workflowrun.Event{
		Kind: eventKind, Step: step.ID, Attempt: 1, Data: payload,
	})
}

func mapContainerCronStatus(status string) (wfStatus, stepStatus, eventKind string) {
	switch status {
	case "pending":
		return "queued", "started", "accepted"
	case "running":
		return "running", "started", "attempt-started"
	case "succeeded":
		return "succeeded", "completed", "finished"
	default:
		return "failed", "failed", "failed"
	}
}
