package cli

import (
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"hostlier/internal/model"
	"hostlier/internal/packageexec"
	"hostlier/internal/workflowrun"
)

// durableWorkflowCommand distinguishes standalone runs from existing deployment workflow recovery.
func durableWorkflowCommand(sub string) bool {
	return sub == "run" || sub == "runs" || sub == "status" || sub == "resume" || sub == "cancel" || sub == "history"
}

// localWorkflow keeps history playback offline while preserving authenticated execution commands.
func (s *session) localWorkflow() error {
	// Playback must never discover credentials or connect to a controller.
	if s.sub == "replay" {
		return s.replayWorkflowHistory()
	}
	return s.remoteCommand()
}

// workflowRunCommand uses the existing authenticated controller transport and approval flow.
func (s *session) workflowRunCommand() error {
	// Creation resolves an installed executable and immutable input.
	if s.sub == "run" {
		return s.startWorkflowRun()
	}
	// Inventory does not require a run identity or mutation approval.
	if s.sub == "runs" && len(s.parsed.args) == 2 {
		return s.getPrint("/v1/workflow-runs")
	}
	// All remaining operations address one exact accepted execution.
	if len(s.parsed.args) != 3 {
		return model.Err("ARGUMENTS", "Use workflow status|resume|cancel|history RUN_ID")
	}
	path := "/v1/workflow-runs/" + url.PathEscape(s.target)
	// Status returns metadata without exporting application data.
	if s.sub == "status" {
		return s.getPrint(path)
	}
	// History has a separate private-file export boundary.
	if s.sub == "history" {
		return s.exportWorkflowHistory(path)
	}
	// Respect the existing local confirmation before requesting a lifecycle mutation.
	if err := s.approve("Apply this workflow lifecycle change? [y/N] "); err != nil {
		return err
	}
	var receipt workflowrun.View
	// Only an acknowledged controller response may be printed as a receipt.
	if err := s.request("POST", path+"/"+s.sub, map[string]any{}, &receipt); err != nil {
		return err
	}
	return s.print(receipt)
}

// startWorkflowRun resolves exact installed bytes and requires a caller-owned retry identity.
func (s *session) startWorkflowRun() error {
	// A caller-owned retry identity is mandatory for durable admission.
	if len(s.parsed.args) != 3 || s.flags["request-id"] == "" {
		return model.Err("ARGUMENTS", "Use workflow run PACKAGE --request-id ID [--file INPUT.json]")
	}
	input, err := s.workflowInput()
	// Invalid input must fail before inventory lookup or approval.
	if err != nil {
		return err
	}
	request := workflowrun.Start{RequestID: s.flags["request-id"], Package: s.target, Input: input, CPU: s.flags["cpu"], Memory: s.flags["memory"]}
	request.Digest, err = s.workflowPackageDigest()
	// Resolve approved installed bytes before asking to execute a new run.
	if err != nil {
		return err
	}
	request.Timeout, err = workflowTimeout(s.flags["for"])
	// Invalid timeouts must be rejected before an approval request is created.
	if err != nil {
		return err
	}
	// Present the private pod execution boundary before starting work.
	if err := s.approve("Run this installed workflow in a private pod? [y/N] "); err != nil {
		return err
	}
	var receipt workflowrun.View
	// Request acceptance through the existing authenticated approval transport.
	if err := s.request("POST", "/v1/workflow-runs", request, &receipt); err != nil {
		return err
	}
	return s.print(receipt)
}

// workflowPackageDigest resolves an installed name to immutable approved execution intent.
func (s *session) workflowPackageDigest() (string, error) {
	var packages []packageexec.Installation
	// Controller inventory verifies installed bytes without invoking user code.
	if err := s.request("GET", "/v1/packages", nil, &packages); err != nil {
		return "", err
	}
	// Match only the explicit package requested by the caller.
	for _, installation := range packages {
		// A mutable name is never sent without its measured digest.
		if installation.Name == s.target {
			return installation.Digest, nil
		}
	}
	return "", model.Err("PACKAGE_NOT_FOUND", "Install this workflow executable on the controller first")
}

// workflowTimeout normalizes the CLI duration into the controller's finite seconds contract.
func workflowTimeout(duration string) (int, error) {
	// Omitted limits use the controller's explicit one-hour default.
	if duration == "" {
		return 0, nil
	}
	value, err := time.ParseDuration(duration)
	// Bound execution even when the controller transport is lost.
	if err != nil || value < time.Second || value > 24*time.Hour {
		return 0, model.Err("ARGUMENTS", "Workflow --for must be between 1s and 24h")
	}
	return int(value / time.Second), nil
}

// workflowInput reads a small JSON document without evaluating source or expanding secret references.
func (s *session) workflowInput() (json.RawMessage, error) {
	// An omitted input file represents an empty JSON object.
	if s.flags["file"] == "" {
		return json.RawMessage(`{}`), nil
	}
	path := s.flags["file"]
	// Resolve local inputs against the command's project directory.
	if !filepath.IsAbs(path) {
		path = filepath.Join(s.cwd, path)
	}
	file, err := os.Open(path)
	// Unavailable input files cannot silently become empty workflow input.
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 65536))
	// Reject invalid or oversized JSON without retaining an unbounded file in memory.
	if err != nil || len(data) >= 65536 || !json.Valid(data) {
		return nil, model.Err("INPUT", "Workflow input must be JSON smaller than 64 KiB")
	}
	return data, nil
}

// exportWorkflowHistory creates a private JSONL file without buffering or replacing another export.
func (s *session) exportWorkflowHistory(path string) error {
	output := s.flags["output"]
	// Private history exports require an explicit file destination.
	if output == "" {
		return model.Err("ARGUMENTS", "Workflow history requires --output FILE.jsonl")
	}
	// Resolve the export path without changing the process working directory.
	if !filepath.IsAbs(output) {
		output = filepath.Join(s.cwd, output)
	}
	file, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	// Exclusive creation protects existing exports from accidental replacement.
	if err != nil {
		return err
	}
	err = s.writeWorkflowHistory(path, json.NewEncoder(file))
	syncErr := file.Sync()
	closeErr := file.Close()
	// Remove failed exports so a partial history cannot look like a completed snapshot.
	if err = errors.Join(err, syncErr, closeErr); err != nil {
		_ = os.Remove(output)
		return err
	}
	return s.print(map[string]string{"file": output, "format": "hostlier-workflow-history-v1"})
}

// writeWorkflowHistory copies a finite, contiguous snapshot even if the execution is still running.
func (s *session) writeWorkflowHistory(path string, encoder *json.Encoder) error {
	var receipt struct {
		Revision int64 `json:"revision"`
	}
	// Status includes the durable revision used to stop a live export at one exact point.
	if err := s.request("GET", path, nil, &receipt); err != nil {
		return err
	}
	var cursor int64
	// Stream bounded pages until the receipt's original revision is covered.
	for cursor < receipt.Revision {
		var events []workflowrun.Event
		// A failed page request must invalidate the incomplete export.
		if err := s.request("GET", path+"/history?after="+strconv.FormatInt(cursor, 10), nil, &events); err != nil {
			return err
		}
		// An empty page before the target revision indicates missing durable history.
		if len(events) == 0 {
			return errors.New("workflow history ended before its retained revision")
		}
		// Preserve the controller's event order while advancing the cursor.
		for _, event := range events {
			// Ignore events appended after the snapshot's chosen revision.
			if event.Sequence > receipt.Revision {
				return nil
			}
			// Refuse a discontinuous history rather than silently skipping an event.
			if event.Sequence != cursor+1 {
				return errors.New("workflow history has a sequence gap")
			}
			// Stop if the destination cannot accept a complete event.
			if err := encoder.Encode(event); err != nil {
				return err
			}
			cursor = event.Sequence
		}
	}
	return nil
}

// replayWorkflowHistory observes a local history file without connecting or invoking activities.
func (s *session) replayWorkflowHistory() error {
	// Offline playback requires exactly one explicitly selected history file.
	if len(s.parsed.args) != 2 || s.flags["file"] == "" {
		return model.Err("ARGUMENTS", "Use workflow replay --file HISTORY.jsonl")
	}
	path := s.flags["file"]
	// Resolve local replay input against the command's project directory.
	if !filepath.IsAbs(path) {
		path = filepath.Join(s.cwd, path)
	}
	file, err := os.Open(path)
	// Unavailable history files cannot trigger a controller fallback.
	if err != nil {
		return err
	}
	defer file.Close()
	// Display recorded events without invoking a worker or its activities.
	return workflowrun.Playback(file, func(event workflowrun.Event) error { return s.print(event) })
}
