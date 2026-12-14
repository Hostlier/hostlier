package cli

import (
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"hostlier/internal/fsguard"
	"hostlier/internal/model"
	"hostlier/internal/packageexec"
	"hostlier/internal/workflowrun"
)

// durableWorkflowCommand distinguishes standalone runs from existing deployment workflow recovery.
func durableWorkflowCommand(sub string) bool {
	return sub == "run" || sub == "runs" || sub == "status" || sub == "resume" || sub == "cancel" || sub == "history" || sub == "signal" || sub == "reconcile-step"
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
	// Signal delivers a JSON payload to one named external wait step.
	if s.sub == "signal" {
		return s.signalWorkflowRun()
	}
	// Reconcile-step records an explicit operator decision for an interrupted infra-op step.
	if s.sub == "reconcile-step" {
		return s.reconcileWorkflowStep()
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

// signalWorkflowRun sends a bounded JSON signal payload to a waiting or active durable run.
func (s *session) signalWorkflowRun() error {
	// Require both the target run ID and the signal name as positional arguments.
	if len(s.parsed.args) != 4 {
		return model.Err("ARGUMENTS", "Use workflow signal RUN_ID SIGNAL_NAME [--file PAYLOAD.json]")
	}
	payload, err := s.workflowInput()
	// Fail before asking for approval when the JSON signal payload is unreadable or invalid.
	if err != nil {
		return err
	}
	// Confirm explicit operator intent before waking or buffering a signal on a durable run.
	if err := s.approve("Deliver this external signal to the workflow run? [y/N] "); err != nil {
		return err
	}
	path := "/v1/workflow-runs/" + url.PathEscape(s.parsed.args[2]) + "/signal/" + url.PathEscape(s.parsed.args[3])
	var receipt workflowrun.View
	// Only print the updated run receipt when the controller acknowledges signal delivery.
	if err := s.request("POST", path, payload, &receipt); err != nil {
		return err
	}
	return s.print(receipt)
}

// reconcileWorkflowStep records an operator's explicit decision ("retry" or "complete") for a blocked infra-op step.
func (s *session) reconcileWorkflowStep() error {
	if len(s.parsed.args) != 4 || s.flags["decision"] == "" {
		return model.Err("ARGUMENTS", "Use workflow reconcile-step RUN_ID STEP_ID --decision retry|complete [--file OUTPUT.json]")
	}
	req := workflowrun.ReconcileStepRequest{
		StepID:   s.parsed.args[3],
		Decision: s.flags["decision"],
	}
	if s.flags["file"] != "" {
		out, err := s.workflowInput()
		if err != nil {
			return err
		}
		req.Output = out
	}
	if err := s.approve("Record this workflow step reconciliation decision and resume the run? [y/N] "); err != nil {
		return err
	}
	path := "/v1/workflow-runs/" + url.PathEscape(s.parsed.args[2]) + "/reconcile"
	var receipt workflowrun.View
	if err := s.request("POST", path, req, &receipt); err != nil {
		return err
	}
	return s.print(receipt)
}

func splitCSV(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	var out []string
	for _, item := range strings.Split(value, ",") {
		item = strings.TrimSpace(item)
		if item != "" {
			out = append(out, item)
		}
	}
	return out
}

// startWorkflowRun resolves exact installed bytes and requires a caller-owned retry identity.
func (s *session) startWorkflowRun() error {
	// A caller-owned retry identity is mandatory for durable admission.
	if len(s.parsed.args) != 3 || s.flags["request-id"] == "" {
		return model.Err("ARGUMENTS", "Use workflow run PACKAGE --request-id ID [--file INPUT.json] [--infra-ops OPS] [--infra-apps APPS] [--infra-resources RES]")
	}
	input, err := s.workflowInput()
	// Invalid input must fail before inventory lookup or approval.
	if err != nil {
		return err
	}
	request := workflowrun.Start{RequestID: s.flags["request-id"], Package: s.target, Input: input, CPU: s.flags["cpu"], Memory: s.flags["memory"]}
	if s.flags["infra-ops"] != "" || s.flags["infra-apps"] != "" || s.flags["infra-resources"] != "" {
		request.Infra = &workflowrun.InfraScope{
			Operations: splitCSV(s.flags["infra-ops"]),
			Apps:       splitCSV(s.flags["infra-apps"]),
			Resources:  splitCSV(s.flags["infra-resources"]),
		}
		if err := workflowrun.ValidateInfraScope(request.Infra); err != nil {
			return model.Err("ARGUMENTS", err.Error())
		}
	}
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
	prompt := "Run this installed workflow in a private pod? [y/N] "
	if request.Infra != nil {
		prompt = "Run this installed workflow in a private pod with approved controller infrastructure access (" + strings.Join(request.Infra.Operations, ",") + ")? [y/N] "
	}
	// Present the private pod execution boundary before starting work.
	if err := s.approve(prompt); err != nil {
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
	if err = fsguard.RestrictToOwner(output, false); err != nil {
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
