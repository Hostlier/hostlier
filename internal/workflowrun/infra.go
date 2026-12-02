package workflowrun

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"hostlier/pkg/workflowkit"
)

// InfraExecutor executes authorized controller infrastructure operations on behalf of a workflow run.
// The workflow pod never holds controller credentials; the controller enforces both the run's approved
// InfraScope and the run owner's live permissions.
type InfraExecutor interface {
	ExecuteInfraOp(ctx context.Context, run Run, op, target string, params map[string]any) (json.RawMessage, error)
}

// InfraOpKind classifies a built-in workflow infrastructure operation as "app", "resource", or "" (unknown).
func InfraOpKind(op string) string {
	switch op {
	case "app-status", "backup-app-database", "backup-volume", "restore-volume", "app-action", "scale-app":
		return "app"
	case "resource-status", "backup-database":
		return "resource"
	default:
		return ""
	}
}

// InfraOpReadOnly reports whether an infrastructure operation has no external side effects and can safely retry.
func InfraOpReadOnly(op string) bool {
	return op == "app-status" || op == "resource-status"
}

// ValidateInfraScope checks that an optional declared workflow infrastructure scope is well-formed, bounded,
// and names exact operations and targets without wildcards.
func ValidateInfraScope(scope *InfraScope) error {
	if scope == nil {
		return nil
	}
	if len(scope.Operations) == 0 || len(scope.Operations) > 16 {
		return errors.New("workflow infra scope requires 1 to 16 operations")
	}
	if len(scope.Apps) > 64 || len(scope.Resources) > 64 {
		return errors.New("workflow infra scope exceeds maximum target count")
	}
	needApp, needResource := false, false
	seenOps := map[string]bool{}
	for _, op := range scope.Operations {
		kind := InfraOpKind(op)
		if kind == "" || seenOps[op] {
			return errors.New("workflow infra scope contains unknown or duplicate operation: " + op)
		}
		seenOps[op] = true
		if kind == "app" {
			needApp = true
		}
		if kind == "resource" {
			needResource = true
		}
	}
	seenApps := map[string]bool{}
	for _, app := range scope.Apps {
		if !namePattern.MatchString(app) || seenApps[app] {
			return errors.New("workflow infra scope contains invalid or duplicate application target")
		}
		seenApps[app] = true
	}
	seenRes := map[string]bool{}
	for _, res := range scope.Resources {
		if !namePattern.MatchString(res) || seenRes[res] {
			return errors.New("workflow infra scope contains invalid or duplicate resource target")
		}
		seenRes[res] = true
	}
	if needApp && len(scope.Apps) == 0 {
		return errors.New("workflow infra scope requires explicit apps for app operations")
	}
	if needResource && len(scope.Resources) == 0 {
		return errors.New("workflow infra scope requires explicit resources for resource operations")
	}
	return nil
}

// InfraScopeAllows reports whether the approved workflow infra scope permits op on target.
// A nil scope denies all infrastructure operations (default-deny).
func InfraScopeAllows(scope *InfraScope, op, target string) bool {
	if scope == nil || target == "" {
		return false
	}
	kind := InfraOpKind(op)
	if kind == "" {
		return false
	}
	opAllowed := false
	for _, allowed := range scope.Operations {
		if allowed == op {
			opAllowed = true
			break
		}
	}
	if !opAllowed {
		return false
	}
	targets := scope.Apps
	if kind == "resource" {
		targets = scope.Resources
	}
	for _, allowed := range targets {
		if allowed == target {
			return true
		}
	}
	return false
}

// SetInfraExecutor attaches the controller-owned infrastructure operation dispatcher.
func (e *Engine) SetInfraExecutor(exec InfraExecutor) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.infra = exec
}

// ReconcileStep records an operator's explicit decision ("complete" or "retry") for an interrupted
// mutating infrastructure operation step so a blocked or failed run can safely resume.
func (e *Engine) ReconcileStep(id string, req ReconcileStepRequest) (Run, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	run, err := e.Get(id)
	if err != nil {
		return run, err
	}
	if run.ExecutionKind() != Application {
		return run, errors.New("deployment workflows require approved inspection and reconciliation")
	}
	if run.Status != "blocked" && run.Status != "failed" {
		return run, errors.New("only blocked or failed workflow runs can reconcile an interrupted step")
	}
	if run.Steps <= 0 || !idPattern.MatchString(req.StepID) {
		return run, errors.New("interrupted infrastructure step not found")
	}
	step, err := e.journal.WorkflowStep(run.ID, run.Steps-1)
	if err != nil || step == nil {
		return run, errors.New("interrupted infrastructure step not found")
	}
	if step.ID != req.StepID || !strings.HasPrefix(step.Name, "infra:") || step.Status == "completed" {
		return run, errors.New("step is not an incomplete infrastructure operation")
	}
	switch req.Decision {
	case "complete":
		out := req.Output
		if len(out) == 0 {
			out = json.RawMessage(`{}`)
		}
		if !validData(out) {
			return run, errors.New("reconciliation output must be valid JSON smaller than 64 KiB")
		}
		step.Status = "completed"
		step.Output = out
		run.Status, run.Outcome, run.Code = "queued", "", ""
		run.Recoveries, run.ReadyAt = 0, 0
		if err := e.commit(&run, step, event("infra-op-reconciled", step, out)); err != nil {
			return run, err
		}
		e.notify()
		return run, nil
	case "retry":
		step.ResumeSafe = true
		step.Recovery = CheckpointRecovery
		run.Status, run.Outcome, run.Code = "queued", "", ""
		run.Recoveries, run.ReadyAt = 0, 0
		if err := e.commit(&run, step, event("infra-op-retry-approved", step, nil)); err != nil {
			return run, err
		}
		e.notify()
		return run, nil
	default:
		return run, errors.New("reconcile decision must be complete or retry")
	}
}

// infraOp deterministically records, executes (via the controller), and replays built-in infra operations.
func (e *Engine) infraOp(s *session, run *Run, message workflowkit.Message) (workflowkit.Reply, bool, error) {
	if s.step != nil || !idPattern.MatchString(message.ID) || !idPattern.MatchString(message.Name) || s.position >= 1000 {
		return workflowkit.Reply{}, false, ErrConflict
	}
	if e.infra == nil {
		return workflowkit.Reply{}, false, errors.New("infrastructure operations unavailable on this controller")
	}
	var req workflowkit.InfraRequest
	if err := json.Unmarshal(message.Data, &req); err != nil || req.Target == "" {
		return workflowkit.Reply{}, false, errors.New("invalid infrastructure operation request")
	}
	readOnly := InfraOpReadOnly(message.Name)
	stepName := "infra:" + message.Name
	step, err := e.journal.WorkflowStep(run.ID, s.position)
	if err != nil {
		return workflowkit.Reply{}, false, err
	}
	if step != nil {
		if step.ID != message.ID || step.Name != stepName || !sameJSON(step.Input, message.Data) {
			return workflowkit.Reply{}, false, ErrConflict
		}
		if step.Status == "completed" {
			s.position++
			return workflowkit.Reply{Action: "replay", Data: step.Output}, false, nil
		}
		// Only read-only ops or operator-reconciled retries may re-execute an interrupted infra-op.
		if !step.CanResume() {
			return workflowkit.Reply{}, false, errors.New("interrupted infrastructure operation requires inspection before retry")
		}
		// Reset mutating retry permission before re-executing so a second crash blocks for fresh inspection.
		if !readOnly {
			step.ResumeSafe = false
			step.Recovery = ManualRecovery
		}
	} else {
		if s.position != run.Steps {
			return workflowkit.Reply{}, false, ErrConflict
		}
		recovery := ManualRecovery
		if readOnly {
			recovery = CheckpointRecovery
		}
		step = &Step{Index: s.position, ID: message.ID, Name: stepName, Input: message.Data, ResumeSafe: readOnly, Recovery: recovery}
		run.Steps++
	}
	if err = e.commit(run, step, BeginActivity(run, step)); err != nil {
		return workflowkit.Reply{}, false, err
	}

	runCopy := *run
	infra := e.infra
	// Release engine mutex while the controller executes the infrastructure operation.
	e.mu.Unlock()
	output, execErr := infra.ExecuteInfraOp(e.ctx, runCopy, message.Name, req.Target, req.Params)
	e.mu.Lock()

	// Re-verify attempt ownership after reacquiring the lock.
	fresh, getErr := e.Get(s.runID)
	if getErr != nil || fresh.Status != "running" || fresh.Attempt != s.attempt {
		return workflowkit.Reply{}, false, ErrConflict
	}
	*run = fresh
	if execErr != nil {
		step.Status = "failed"
		_ = e.commit(run, step, event("infra-op-failed", step, nil))
		return workflowkit.Reply{}, false, execErr
	}
	if !validData(output) {
		output = json.RawMessage(`{}`)
	}
	step.Status = "completed"
	step.Output = output
	if err = e.commit(run, step, event("infra-op-completed", step, output)); err != nil {
		return workflowkit.Reply{}, false, err
	}
	s.position++
	return workflowkit.Reply{Action: "completed", Data: output}, false, nil
}
