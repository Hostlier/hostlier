// Package cron manages scheduled Hostlier cron jobs and provides bundle target
// extensions for cloudsdk.CreateOptions.
package cron

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"

	sdkproject "hostlier/packages/cloud-sdk-go/internal/project"
	"hostlier/packages/cloud-sdk-go/internal/transport"
)

// Options configures a standalone Hostlier cron management client.
type Options struct {
	CredentialFile string
}

// Client inspects and controls scheduled Hostlier cron jobs directly over gRPC.
type Client struct {
	api *transport.Client
}

// Open validates the private controller credential file without contacting a controller.
func Open(options Options) (*Client, error) {
	api, err := transport.New(options.CredentialFile)
	if err != nil {
		return nil, err
	}
	return &Client{api: api}, nil
}

// Close releases idle connections held by the cron client.
func (c *Client) Close() {
	if c != nil && c.api != nil {
		c.api.Close()
	}
}

// Status describes a standalone or service-attached cron schedule.
type Status struct {
	Name, Status, Schedule, TimeZone, Revision string
	Workflow                                   *Workflow `json:"workflow,omitempty"`
	HTTP                                       *HTTP     `json:"http,omitempty"`
}

// Run summarizes one recorded cron execution.
type Run struct {
	ID, Status, Trigger, CreatedAt, ScheduledAt, FinishedAt string
}

// Operation identifies accepted work and the Job created by RunNow.
type Operation struct {
	OperationID string `json:"operationId"`
	RunID       string `json:"runId,omitempty"`
}

// Status reads the current state and revision of a cron name or SERVICE/JOB target.
func (c *Client) Status(ctx context.Context, name string) (Status, error) {
	var status Status
	path, err := cronPath(name)
	if err != nil {
		return status, err
	}
	err = c.api.Request(ctx, "GET", path, nil, &status)
	return status, err
}

// History returns recent executions for a cron name or SERVICE/JOB target.
func (c *Client) History(ctx context.Context, name string) ([]Run, error) {
	path, err := cronPath(name)
	if err != nil {
		return nil, err
	}
	var result struct{ Runs []Run }
	err = c.api.Request(ctx, "GET", path+"/runs", nil, &result)
	return result.Runs, err
}

// Logs reads the last tail lines of a specific run. A nil tail uses the controller default.
func (c *Client) Logs(ctx context.Context, name, runID string, tail *int) (string, error) {
	path, err := cronPath(name)
	if err != nil {
		return "", err
	}
	route, err := cronLogsPath(path, runID, tail)
	if err != nil {
		return "", err
	}
	var result struct{ Text string }
	err = c.api.Request(ctx, "GET", route, nil, &result)
	return result.Text, err
}

// Pause suspends scheduled triggering without removing history.
func (c *Client) Pause(ctx context.Context, name string) (Operation, error) {
	return c.mutate(ctx, "pause", name)
}

// Resume re-enables a paused schedule.
func (c *Client) Resume(ctx context.Context, name string) (Operation, error) {
	return c.mutate(ctx, "resume", name)
}

// RunNow triggers an immediate execution and returns its operation and run IDs.
func (c *Client) RunNow(ctx context.Context, name string) (Operation, error) {
	return c.mutate(ctx, "run-now", name)
}

// Delete removes a scheduled workload through Hostlier's approval flow.
func (c *Client) Delete(ctx context.Context, name string) (Operation, error) {
	return c.mutate(ctx, "delete", name)
}

func (c *Client) mutate(ctx context.Context, action, name string) (Operation, error) {
	var receipt Operation
	path, err := cronPath(name)
	if err != nil {
		return receipt, err
	}
	var status Status
	if err := c.api.Request(ctx, "GET", path, nil, &status); err != nil {
		return receipt, err
	}
	if status.Revision == "" {
		return receipt, errors.New("controller returned no cron revision")
	}
	wireAction := action
	if wireAction == "run-now" {
		wireAction = "run"
	}
	result, operation, err := c.api.ApproveOperation(ctx, "POST", path+"/action", map[string]string{"action": wireAction, "revision": status.Revision})
	if err != nil {
		// A known accepted ID lets callers inspect uncertain operations without submitting again.
		_ = json.Unmarshal([]byte(result.Stdout), &receipt)
		if operation.RunID != "" {
			receipt.RunID = operation.RunID
		}
		return receipt, err
	}
	if err := json.Unmarshal([]byte(result.Stdout), &receipt); err != nil {
		return receipt, err
	}
	if operation.RunID != "" {
		receipt.RunID = operation.RunID
	}
	if receipt.OperationID == "" || action == "run-now" && receipt.RunID == "" {
		return receipt, errors.New("controller returned an incomplete cron receipt")
	}
	return receipt, nil
}

func cronPath(name string) (string, error) {
	app, job, attached := strings.Cut(name, "/")
	if !validCronName(app) || attached && !validCronName(job) {
		return "", errors.New("use a cron name or SERVICE/JOB")
	}
	path := "/v1/apps/" + app + "/cron"
	if attached {
		path += "/jobs/" + job
	}
	return path, nil
}

func validCronName(name string) bool {
	return sdkproject.AppName.MatchString(name) && !strings.HasSuffix(name, "-")
}

var cronRunID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,61}[a-z0-9]$`)

func cronLogsPath(path, runID string, tail *int) (string, error) {
	if !cronRunID.MatchString(runID) {
		return "", errors.New("invalid Hostlier cron run ID")
	}
	path += "/runs/" + runID + "/logs"
	if tail != nil {
		if *tail < 0 || *tail > 10000 {
			return "", errors.New("cron log tail must be between 0 and 10000")
		}
		path += "?tail=" + strconv.Itoa(*tail)
	}
	return path, nil
}
