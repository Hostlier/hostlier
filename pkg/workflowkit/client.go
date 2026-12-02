package workflowkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"
)

// Transport permits reuse of an authenticated controller connection without serializing Go contexts.
type Transport interface {
	Request(context.Context, string, string, any, any) error
}

// Client starts and observes durable workflows through the controller's normal authority boundary.
type Client struct {
	transport Transport
	poll      time.Duration
}

// NewClient uses an existing authenticated Hostlier transport, including injected test adapters.
func NewClient(transport Transport) *Client { return &Client{transport: transport, poll: time.Second} }

// RunOptions binds a caller-owned retry identity to exact installed code and finite execution limits.
type RunOptions struct {
	RequestID      string `json:"requestId"`
	Digest         string `json:"digest,omitempty"`
	CPU            string `json:"cpu,omitempty"`
	Memory         string `json:"memory,omitempty"`
	TimeoutSeconds int    `json:"timeoutSeconds,omitempty"`
}

// Run is a durable metadata receipt, excluding private inputs, outputs and checkpoints.
type Run struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Status      string `json:"status"`
	Code        string `json:"code,omitempty"`
	Package     string `json:"package,omitempty"`
	Digest      string `json:"digest,omitempty"`
	Name        string `json:"name,omitempty"`
	Version     string `json:"version,omitempty"`
	OperationID string `json:"operationId,omitempty"`
	Application string `json:"application,omitempty"`
	Attempt     int    `json:"attempt"`
	Steps         int    `json:"steps"`
	Revision      int64  `json:"revision"`
	WakeAt        int64  `json:"wakeAt,omitempty"`
	WaitingSignal string `json:"waitingSignal,omitempty"`
	CreatedAt     int64  `json:"createdAt"`
	UpdatedAt     int64  `json:"updatedAt"`
}

// RunError preserves the terminal receipt without exposing private activity diagnostics.
type RunError struct{ Run Run }

// Error reports the terminal lifecycle state rather than replaying an activity error string.
func (e *RunError) Error() string {
	return fmt.Sprintf("workflow %s is %s (%s)", e.Run.ID, e.Run.Status, e.Run.Code)
}

// RunWorkflow starts an installed application workflow with serializable inputs and a Go request context.
// Once accepted, cancellation of ctx does not cancel the durable run; use Cancel explicitly.
func (c *Client) RunWorkflow(ctx context.Context, name string, input any, options RunOptions) (Run, error) {
	var result Run
	// A stable request identity makes retry after a lost response safe.
	if options.RequestID == "" || !portableName.MatchString(name) {
		return result, errors.New("workflow name and request ID are required")
	}
	data, err := json.Marshal(input)
	// Go context values are never part of the wire input; callers pass explicit application data.
	if err != nil || len(data) >= MaxMessageBytes/2 {
		return result, errors.New("workflow input must be JSON smaller than 64 KiB")
	}
	// Explicit digests avoid selecting mutable installed code during retries.
	if options.Digest == "" {
		options.Digest, err = c.installedDigest(ctx, name)
		// Missing code cannot fall back to another package.
		if err != nil {
			return result, err
		}
	}
	request := struct {
		RunOptions
		Package string          `json:"package"`
		Input   json.RawMessage `json:"input"`
	}{options, name, data}
	err = c.mutate(ctx, "/v1/workflow-runs", request, &result)
	return result, err
}

// installedDigest resolves the controller's protected inventory without invoking package code.
func (c *Client) installedDigest(ctx context.Context, name string) (string, error) {
	var installed []struct {
		Name   string `json:"name"`
		Digest string `json:"digest"`
	}
	// Inventory uses the same signed connection and caller cancellation as submission.
	if err := c.request(ctx, "GET", "/v1/packages", nil, &installed); err != nil {
		return "", err
	}
	// Names are selectors only; the accepted run always includes measured bytes.
	for _, item := range installed {
		// Return only the explicitly requested package.
		if item.Name == name {
			return item.Digest, nil
		}
	}
	return "", errors.New("workflow package is not installed")
}

// Status observes the retained execution without acquiring effect authority.
func (c *Client) Status(ctx context.Context, id string) (Run, error) {
	var result Run
	err := c.request(ctx, "GET", "/v1/workflow-runs/"+url.PathEscape(id), nil, &result)
	return result, err
}

// Wait observes one accepted run; a cancelled wait leaves execution and its recovery state intact.
func (c *Client) Wait(ctx context.Context, id string) (Run, error) {
	last := Run{ID: id}
	// Polling is bounded by the caller's context and never resubmits workflow input.
	for {
		run, err := c.Status(ctx, id)
		// Keep the accepted identity even if the first status request is cancelled.
		if err != nil {
			return last, err
		}
		last = run
		// The controller owns completion independently of this observer.
		switch run.Status {
		case "succeeded": // Durable success includes completed resource cleanup.
			return run, nil // Durable success includes completed resource cleanup.
		case "failed", "blocked", "cancelled":
			return run, &RunError{Run: run} // Terminal receipts remain inspectable.
		case "queued", "running", "cleanup", "waiting": // Keep observing the same execution identity.
		default:
			return run, errors.New("unknown workflow status") // New protocol states require an SDK update.
		}
		// Context cancellation affects only this wait.
		if err := pauseClient(ctx, c.poll); err != nil {
			return run, err
		}
	}
}

// Result explicitly retrieves private output after successful completion.
func (c *Client) Result(ctx context.Context, id string, output any) error {
	return c.request(ctx, "GET", "/v1/workflow-runs/"+url.PathEscape(id)+"/result", nil, output)
}

// Cancel requests durable revocation and cleanup through existing human approval.
func (c *Client) Cancel(ctx context.Context, id string) (Run, error) {
	return c.change(ctx, id, "cancel")
}

// Resume requests another safe application attempt without overriding deployment inspection.
func (c *Client) Resume(ctx context.Context, id string) (Run, error) {
	return c.change(ctx, id, "resume")
}

// Signal delivers an external JSON payload to a durable workflow run waiting on signalName.
func (c *Client) Signal(ctx context.Context, id, signalName string, payload any) (Run, error) {
	var result Run
	// Reject non-portable signal names before encoding or sending over HTTP.
	if !portableName.MatchString(signalName) {
		return result, errors.New("signal requires a portable signal name")
	}
	// Normalize nil payloads to an empty JSON object for deterministic replay.
	if payload == nil {
		payload = map[string]any{}
	}
	data, err := json.Marshal(payload)
	// Enforce the bounded signal payload size limit before calling the controller.
	if err != nil || len(data) >= 64*1024 {
		return result, errors.New("signal payload must be JSON smaller than 64 KiB")
	}
	err = c.mutate(ctx, "/v1/workflow-runs/"+url.PathEscape(id)+"/signal/"+url.PathEscape(signalName), json.RawMessage(data), &result)
	return result, err
}

// change shares the exact mutation contract across application lifecycle actions.
func (c *Client) change(ctx context.Context, id, action string) (Run, error) {
	var result Run
	err := c.mutate(ctx, "/v1/workflow-runs/"+url.PathEscape(id)+"/"+action, map[string]any{}, &result)
	return result, err
}

// RunAndWait provides typed inputs and outputs while preserving the accepted receipt on wait failure.
func RunAndWait[I, O any](ctx context.Context, client *Client, name string, input I, options RunOptions) (O, Run, error) {
	var output O
	run, err := client.RunWorkflow(ctx, name, input, options)
	// A pending approval is returned before any execution is claimed.
	if err != nil {
		return output, run, err
	}
	run, err = client.Wait(ctx, run.ID)
	// Keep the run ID available when the caller cancels or execution fails.
	if err != nil {
		return output, run, err
	}
	err = client.Result(ctx, run.ID, &output)
	return output, run, err
}

// pauseClient releases its timer promptly when a caller stops observing.
func pauseClient(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	// No polling delay may outlive the caller's cancellation.
	select {
	case <-ctx.Done(): // Detached controller work remains accepted.
		return ctx.Err() // Detached controller work remains accepted.
	case <-timer.C:
		return nil // Continue observing the same durable identity.
	}
}

// request rejects an unconfigured client before attempting any controller operation.
func (c *Client) request(ctx context.Context, method, path string, input, output any) error {
	// A cancelled context must never result in a newly submitted execution.
	if err := ctx.Err(); err != nil {
		return err
	}
	// Custom transports are optional only when OpenClient constructed the signed transport.
	if c == nil || c.transport == nil {
		return errors.New("workflow client requires an authenticated transport")
	}
	return c.transport.Request(ctx, method, path, input, output)
}
