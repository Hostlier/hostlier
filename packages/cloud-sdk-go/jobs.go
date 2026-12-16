package cloudsdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	sdkproject "hostlier/packages/cloud-sdk-go/internal/project"
)

var jobIdentifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)

// Job is an actor-owned durable controller receipt. Application is the saved
// completion snapshot, not a live readiness probe. ApprovalID may require owner review.
type Job struct {
	ID           string             `json:"id"`
	Name         string             `json:"name"`
	Action       string             `json:"action"`
	BundleDigest string             `json:"bundleDigest"`
	Status       string             `json:"status"`
	Phase        string             `json:"phase"`
	ApprovalID   string             `json:"approvalId,omitempty"`
	OperationID  string             `json:"operationId,omitempty"`
	Application  *ApplicationStatus `json:"application,omitempty"`
	Error        *JobError          `json:"error,omitempty"`
}

// JobError contains only the controller's public failure code and message.
type JobError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *JobError) Error() string { return e.Code + ": " + e.Message }
func (j Job) Terminal() bool {
	return j.Status != "queued" && j.Status != "running" && j.Status != "pending"
}

// JobRunner is the optional durable-job transport for custom Runner adapters.
// The built-in adapter uses native gRPC Command and WatchJob exclusively.
type JobRunner interface {
	SubmitJob(context.Context, json.RawMessage) (Job, error)
	GetJob(context.Context, string) (Job, error)
	WatchJob(context.Context, string, func(Job) error) error
}

type jobRequest struct {
	RequestID    string         `json:"requestId"`
	Action       string         `json:"action"`
	Name         string         `json:"name"`
	BundleDigest string         `json:"bundleDigest"`
	Spec         map[string]any `json:"spec,omitempty"`
	Expected     map[string]any `json:"expected,omitempty"`
}

type pendingJob struct {
	Action       string         `json:"action"`
	Project      map[string]any `json:"project"`
	BundleDigest string         `json:"bundleDigest"`
	Request      *jobRequest    `json:"jobRequest"`
	JobID        string         `json:"jobId,omitempty"`
}

// SubmitEnsure durably accepts create-or-verify work before planning or approval.
// Reuse requestID after a lost response; changed intent with that ID is rejected.
func (c *Client) SubmitEnsure(ctx context.Context, input CreateOptions, requestID string) (Job, error) {
	project, err := c.createProjectContext(ctx, input)
	if err != nil {
		return Job{}, err
	}
	return c.submitJob(ctx, input.Name, "ensure", requestID, project)
}

// SubmitUpgrade accepts an explicit target-bundle replacement with all desired overrides.
func (c *Client) SubmitUpgrade(ctx context.Context, input CreateOptions, requestID string) (Job, error) {
	project, err := c.createProjectContext(ctx, input)
	if err != nil {
		return Job{}, err
	}
	return c.submitJob(ctx, input.Name, "upgrade", requestID, project)
}
func (c *Client) SubmitStart(ctx context.Context, name, requestID string) (Job, error) {
	return c.submitJob(ctx, name, "start", requestID, nil)
}
func (c *Client) SubmitStop(ctx context.Context, name, requestID string) (Job, error) {
	return c.submitJob(ctx, name, "stop", requestID, nil)
}

// SubmitDelete retains data. SubmitPurge permanently deletes it.
func (c *Client) SubmitDelete(ctx context.Context, name, requestID string) (Job, error) {
	return c.submitJob(ctx, name, "delete", requestID, nil)
}

// SubmitPurge asks the controller to finish opted-in package cleanup before retiring this instance.
func (c *Client) SubmitPurge(ctx context.Context, name, requestID string) (Job, error) {
	return c.submitJob(ctx, name, "purge", requestID, nil)
}

func (c *Client) jobRunner() (JobRunner, error) {
	runner, ok := c.runner.(JobRunner)
	if !ok {
		return nil, errors.New("Hostlier adapter does not support durable gRPC jobs")
	}
	return runner, nil
}

// submitJob journals immutable input before the first remote acceptance attempt.
func (c *Client) submitJob(ctx context.Context, name, action, requestID string, project map[string]any) (Job, error) {
	if !jobIdentifier.MatchString(requestID) {
		return Job{}, errors.New("invalid provisioning request ID")
	}
	runner, err := c.jobRunner()
	if err != nil {
		return Job{}, err
	}
	directory, err := c.directory(name)
	if err != nil {
		return Job{}, err
	}
	var job Job
	_, err = c.locked(directory, func() (Result, error) {
		record, err := c.jobRecord(directory, name, action, requestID, project)
		if err != nil {
			return Result{}, err
		}
		if err := c.prepareJobPending(directory, record); err != nil {
			return Result{}, err
		}
		body, _ := json.Marshal(record.Request)
		job, err = runner.SubmitJob(ctx, body)
		if err != nil {
			return Result{}, err
		}
		return Result{}, c.recordJobAcceptance(directory, &record, job)
	})
	return job, err
}

// jobRecord reuses the original expected state even after an earlier job finished.
func (c *Client) jobRecord(directory, name, action, requestID string, project map[string]any) (pendingJob, error) {
	var record pendingJob
	path := filepath.Join(directory, "job-"+requestID+".json")
	data, err := os.ReadFile(path)
	if err == nil {
		if json.Unmarshal(data, &record) != nil || !c.matchesJobRecord(record, name, action, requestID, project) {
			return record, errors.New("request ID already used for different provisioning intent")
		}
		return record, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return record, err
	}
	record, err = c.newJobRecord(directory, name, action, requestID, project)
	if err != nil {
		return record, err
	}
	data, err = json.Marshal(record)
	if err != nil {
		return record, err
	}
	return record, atomicWrite(path, data)
}

// matchesJobRecord binds the local request identity to its original public intent.
func (c *Client) matchesJobRecord(record pendingJob, name, action, requestID string, project map[string]any) bool {
	if record.Request == nil {
		return false
	}
	request := record.Request
	return request.RequestID == requestID && request.Name == name && request.Action == action && record.BundleDigest == c.digest && (project == nil || projectDigest(record.Project) == projectDigest(project))
}

// newJobRecord checks local ownership before retaining a new controller intent.
func (c *Client) newJobRecord(directory, name, action, requestID string, project map[string]any) (pendingJob, error) {
	var record pendingJob
	if err := noPending(directory); err != nil {
		return record, err
	}
	if _, err := os.Stat(filepath.Join(directory, "retired.json")); err == nil {
		return record, errors.New("this instance name was retired; use a new identity")
	} else if !errors.Is(err, os.ErrNotExist) {
		return record, err
	}
	expected, err := c.expectedJobProject(directory, name, action, project)
	if err != nil {
		return record, err
	}
	request := &jobRequest{RequestID: requestID, Action: action, Name: name, BundleDigest: c.digest, Expected: expected}
	if project != nil {
		request.Spec, err = clone(project)
		if err != nil {
			return record, err
		}
		if err := sdkproject.LowerStoredReferences(request.Spec, false); err != nil {
			return record, err
		}
	} else {
		project = expected
	}
	pendingAction := action
	if action == "ensure" {
		pendingAction = "deploy"
	} else if action == "upgrade" {
		pendingAction = "update"
	}
	return pendingJob{Action: pendingAction, Project: project, BundleDigest: c.digest, Request: request}, nil
}

// expectedJobProject supplies the exact saved specification for controller drift checks.
func (c *Client) expectedJobProject(directory, name, action string, project map[string]any) (map[string]any, error) {
	if action == "upgrade" {
		return c.loadBundle(directory, name, "")
	}
	if action != "ensure" {
		return c.load(directory, name)
	}
	data, err := os.ReadFile(filepath.Join(directory, "instance.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var metadata struct {
		CreateDigest string `json:"createDigest"`
	}
	if json.Unmarshal(data, &metadata) != nil || metadata.CreateDigest == "" || metadata.CreateDigest != projectDigest(project) {
		return nil, errors.New("requested instance project differs from the retained create intent")
	}
	return c.load(directory, name)
}

// prepareJobPending blocks conflicting mutations without retaining a process lock during execution.
func (c *Client) prepareJobPending(directory string, record pendingJob) error {
	path := filepath.Join(directory, "pending.json")
	data, err := os.ReadFile(path)
	if err == nil {
		var current pendingJob
		if json.Unmarshal(data, &current) != nil || current.Request == nil {
			return errors.New("another change has a pending result")
		}
		if current.Request.RequestID != record.Request.RequestID || current.Request.Action != record.Request.Action {
			return errors.New("another change has a pending result")
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if record.JobID != "" {
		return nil
	} // Already finalized; keep retries observational.
	data, err = json.Marshal(record)
	if err != nil {
		return err
	}
	return atomicWrite(path, data)
}

// recordJobAcceptance makes a received job ID recoverable before returning to Registry.
func (c *Client) recordJobAcceptance(directory string, record *pendingJob, job Job) error {
	if err := validateJob(job, ""); err != nil {
		return err
	}
	if job.Name != record.Request.Name || job.Action != record.Request.Action || job.BundleDigest != c.digest {
		return errors.New("controller returned a mismatched provisioning receipt")
	}
	record.JobID = job.ID
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if err := atomicWrite(filepath.Join(directory, "job-"+record.Request.RequestID+".json"), data); err != nil {
		return err
	}
	path := filepath.Join(directory, "pending.json")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return atomicWrite(path, data)
}

// GetJob reads durable state without changing local instance records.
func (c *Client) GetJob(ctx context.Context, id string) (Job, error) {
	if !jobIdentifier.MatchString(id) {
		return Job{}, errors.New("invalid provisioning job ID")
	}
	runner, err := c.jobRunner()
	if err != nil {
		return Job{}, err
	}
	job, err := runner.GetJob(ctx, id)
	if err == nil {
		err = validateJob(job, id)
	}
	return job, err
}

// WatchJob streams replacements through gRPC and reconnects after transport
// interruption. Cancelling observation never cancels the controller job.
// It does not finalize local state; call WaitJob to reconcile a terminal job.
func (c *Client) WatchJob(ctx context.Context, id string, observe func(Job) error) error {
	if !jobIdentifier.MatchString(id) || observe == nil {
		return errors.New("job ID and observer are required")
	}
	runner, err := c.jobRunner()
	if err != nil {
		return err
	}
	return runner.WatchJob(ctx, id, func(job Job) error {
		if err := validateJob(job, id); err != nil {
			return err
		}
		return observe(job)
	})
}

// WaitJob waits for a terminal receipt and reconciles this client's matching
// pending record. It also works after reopening the SDK following a process crash.
func (c *Client) WaitJob(ctx context.Context, id string) (Job, error) {
	var latest Job
	err := c.WatchJob(ctx, id, func(job Job) error { latest = job; return nil })
	if err != nil {
		return latest, err
	}
	if !latest.Terminal() || latest.ID == "" {
		return latest, errors.New("job stream ended before a terminal receipt")
	}
	if latest.Status != "succeeded" {
		// A pre-operation rejection has no effects. A confirmed package cleanup failure is
		// also retryable with a fresh purge ID because the controller retains the original object IDs.
		retryPurge := latest.Action == "purge" && latest.Error != nil && latest.Error.Code == "PACKAGE_PURGE_FAILED"
		if latest.Status == "failed" && (latest.OperationID == "" || retryPurge) {
			if err := c.clearRejectedJob(latest); err != nil {
				return latest, err
			}
		}
		if latest.Error != nil {
			return latest, latest.Error
		}
		return latest, fmt.Errorf("Hostlier job %s", latest.Status)
	}
	return latest, c.finalizeJob(ctx, latest)
}

func validateJob(job Job, id string) error {
	if !jobIdentifier.MatchString(job.ID) || id != "" && job.ID != id || !appName.MatchString(job.Name) || job.BundleDigest == "" {
		return errors.New("invalid controller provisioning receipt")
	}
	switch job.Status {
	case "queued", "running", "pending", "succeeded", "failed", "needs_attention":
		return nil
	}
	return errors.New("invalid controller provisioning status")
}

func (c *Client) finalizeJob(ctx context.Context, job Job) error {
	directory, err := c.directory(job.Name)
	if err != nil {
		return err
	}
	_, err = c.locked(directory, func() (Result, error) {
		data, err := os.ReadFile(filepath.Join(directory, "pending.json"))
		if errors.Is(err, os.ErrNotExist) {
			return Result{}, nil
		}
		if err != nil {
			return Result{}, err
		}
		var record pendingJob
		if json.Unmarshal(data, &record) != nil || record.Request == nil || record.JobID != job.ID || record.BundleDigest != job.BundleDigest || job.BundleDigest != c.digest || record.Request.Action != job.Action {
			return Result{}, errors.New("job does not match this client's pending instance; use its original bundle and state directory")
		}
		if job.Action == "purge" {
			return Result{}, c.markRetired(directory, job.Name, "purged")
		}
		if job.Application == nil || job.Application.Name != job.Name || job.Application.Spec["name"] != job.Name {
			return Result{}, errors.New("job has no confirmed application snapshot")
		}
		project, err := confirmedSpec(*job.Application)
		if err != nil {
			return Result{}, err
		}
		// Refuse to overwrite subsequent out-of-band changes during local recovery.
		if err := c.assertCurrent(ctx, directory, job.Name, project); err != nil {
			return Result{}, err
		}
		// saveObserved uses the original create intent for Ensure fingerprints.
		action := record.Action
		if action == "ensure" {
			record.Action = "deploy"
		} else if action == "upgrade" {
			record.Action = "update"
		}
		encoded, _ := json.Marshal(record)
		if err := atomicWrite(filepath.Join(directory, "pending.json"), encoded); err != nil {
			return Result{}, err
		}
		return Result{}, c.saveObserved(directory, job.Name, project)
	})
	return err
}

// clearRejectedJob releases only the matching receipt, preserving the saved instance for an explicit retry.
func (c *Client) clearRejectedJob(job Job) error {
	directory, err := c.directory(job.Name)
	if err != nil {
		return err
	}
	_, err = c.locked(directory, func() (Result, error) {
		data, err := os.ReadFile(filepath.Join(directory, "pending.json"))
		if errors.Is(err, os.ErrNotExist) {
			return Result{}, nil
		}
		if err != nil {
			return Result{}, err
		}
		var record pendingJob
		if json.Unmarshal(data, &record) != nil || record.JobID != job.ID || record.BundleDigest != job.BundleDigest || job.BundleDigest != c.digest {
			return Result{}, errors.New("rejected job does not match pending intent")
		}
		return Result{}, os.Remove(filepath.Join(directory, "pending.json"))
	})
	return err
}
