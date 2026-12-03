package controller

import (
	"context"
	"encoding/json"
	"errors"
	"hostlier/internal/config"
	"hostlier/internal/model"
	"hostlier/pkg/workflow"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// workflowFixtureInspect models a read-only provider lookup following a lost mutation response.
func workflowFixtureInspect(req workflow.Request, response workflow.Response) int {
	path, _ := req.Step.Config["evidence"].(string)
	evidence, err := os.ReadFile(path)
	// Missing evidence cannot establish absence or completion of an external mutation.
	if err != nil {
		return 7
	}
	var prepared map[string]string
	// Inspect must receive exactly the protected original credentials and predecessor binding.
	if json.Unmarshal(req.Prepared, &prepared) != nil || prepared["private"] != "private-fused-token" || req.Inputs["connection"] == "" {
		return 8
	}
	response.Inspection = &workflow.Inspection{Status: workflow.InspectStatus(evidence)}
	// Independent evidence of completion can recover the lost private result.
	if response.Inspection.Status == workflow.Completed {
		state, _ := json.Marshal(map[string]string{"owned": req.Key})
		response.Inspection.Result = &workflow.Result{State: state, Outputs: map[string]string{"url": "postgres://app:generated-private-password@db.example/" + req.Step.ID}}
	}
	json.NewEncoder(os.Stdout).Encode(response)
	return 0
}

// failedRecoveryFixture creates real subprocess effects with a lost response and durable uncertain state.
func failedRecoveryFixture(t *testing.T) (*Controller, *recordingRuntime, model.Project, string, string) {
	t.Helper()
	dir := t.TempDir()
	installWorkflowFixture(t, dir)
	runtime := &recordingRuntime{}
	c := newTestController(t, dir, runtime, nil)
	_, _ = call(t, c, true, "PUT", "/v1/secrets/fused-token", map[string]any{"value": "private-fused-token", "requestId": "upload"}, "")
	spec := project()
	journal, evidence := filepath.Join(dir, "journal"), filepath.Join(dir, "evidence")
	spec.Workflow = workflowSpec(journal)
	spec.Workflow.Steps[0].Config["fail"] = true
	spec.Workflow.Steps[0].Config["evidence"] = evidence
	setRecoveryEvidence(t, evidence, workflow.Completed)
	status, plan := call(t, c, true, "POST", "/v1/plans", map[string]any{"spec": spec}, "")
	// Accepted provisioning must fail before app deployment while retaining its predecessor.
	if status != 200 || resourceApply(t, c, plan, "lost-response")["status"] != "failed" {
		t.Fatal("failed to establish uncertain workflow", plan)
	}
	closeController(t, c)
	c = newTestController(t, dir, runtime, nil)
	// Every test leaves its restarted writer closed for temporary-directory cleanup.
	t.Cleanup(func() { closeController(t, c) })
	return c, runtime, spec, journal, evidence
}

// setRecoveryEvidence changes independently observed remote state without editing controller records.
func setRecoveryEvidence(t *testing.T, path string, status workflow.InspectStatus) {
	t.Helper()
	// Only the fixture's external evidence file may establish the observed result.
	if err := os.WriteFile(path, []byte(status), 0600); err != nil {
		t.Fatal(err)
	}
}

// recoveryPreview obtains safe inspection metadata through the authenticated controller boundary.
func recoveryPreview(t *testing.T, c *Controller, expected workflow.InspectStatus) map[string]any {
	t.Helper()
	status, review := call(t, c, true, "GET", "/v1/workflows/sample/database", nil, "")
	// Neither successful inspection nor its response may contain private result values.
	if status != 200 || review["status"] != string(expected) {
		t.Fatal(status, review)
	}
	assertWorkflowPrivate(t, c, c.opts.StateDir, review)
	return review
}

// reconcileRecovery submits the precise evidence fingerprint shown by the preceding review.
func reconcileRecovery(t *testing.T, c *Controller, review map[string]any, approved bool) (int, map[string]any) {
	t.Helper()
	return call(t, c, true, "POST", "/v1/workflows/sample/database", map[string]any{"approved": approved, "fingerprint": review["fingerprint"]}, "")
}

// TestWorkflowRecoveryProcessE2E restores lost subprocess results after restart without replaying effects.
func TestWorkflowRecoveryProcessE2E(t *testing.T) {
	c, runtime, spec, journal, _ := failedRecoveryFixture(t)
	review := recoveryPreview(t, c, workflow.Completed)
	status, denied := reconcileRecovery(t, c, review, false)
	// Read-only inspection and rejected approval leave external effects unchanged.
	if status == 200 || code(denied) != "APPROVAL_REQUIRED" {
		t.Fatal(status, denied)
	}
	status, recovered := reconcileRecovery(t, c, review, true)
	// Explicit approval records verified encrypted results, not another apply request.
	if status != 200 {
		t.Fatal(status, recovered)
	}
	_, plan := call(t, c, true, "POST", "/v1/plans", map[string]any{"spec": spec}, "")
	// A new approved deployment consumes recovered output and the successful predecessor.
	if op := resourceApply(t, c, plan, "after-recovery"); op["status"] != "succeeded" || runtime.values["DATABASE_URL"] == "" {
		t.Fatal(op)
	}
	raw, err := os.ReadFile(journal)
	// Both external effects occurred exactly once despite response loss and controller restart.
	if err != nil || string(raw) != "instance\ndatabase\n" {
		t.Fatal("recovery replayed external work", string(raw), err)
	}
	assertWorkflowPrivate(t, c, c.opts.StateDir, recovered)
}

// TestWorkflowRecoveryEvidenceChangesRequireNewApproval refuses changed or inconclusive observations.
func TestWorkflowRecoveryEvidenceChangesRequireNewApproval(t *testing.T) {
	c, _, _, _, evidence := failedRecoveryFixture(t)
	review := recoveryPreview(t, c, workflow.Completed)
	setRecoveryEvidence(t, evidence, workflow.Uncertain)
	status, denied := reconcileRecovery(t, c, review, true)
	// A previously reviewed completed outcome cannot override a newer uncertain observation.
	if status == 200 || code(denied) != "APPROVAL_REQUIRED" {
		t.Fatal(status, denied)
	}
	review = recoveryPreview(t, c, workflow.Uncertain)
	status, denied = reconcileRecovery(t, c, review, true)
	// Even an explicitly approved uncertain outcome remains blocked.
	if status == 200 || code(denied) != "WORKFLOW_UNCERTAIN" {
		t.Fatal(status, denied)
	}
	setRecoveryEvidence(t, evidence, workflow.NotStarted)
	review = recoveryPreview(t, c, workflow.NotStarted)
	status, result := reconcileRecovery(t, c, review, true)
	// Independently verified absence clears only the uncertain reservation for later planning.
	if status != 200 || c.state.WorkflowRecords[c.state.WorkflowNamespace+"/sample/database"] != nil {
		t.Fatal(status, result)
	}
}

// TestWorkflowRecoveryPinsAttemptCredentials rejects ambiguous historical approvals with identical configurations.
func TestWorkflowRecoveryPinsAttemptCredentials(t *testing.T) {
	step := workflow.Step{ID: "db", Package: "postgres"}
	old := WorkflowPlan{ID: "old", Key: "owner/app/db", Step: step}
	current := old
	current.ID = "current"
	c := &Controller{state: State{Operations: map[string]*Operation{"old": {Workflow: []WorkflowPlan{old}}, "current": {Workflow: []WorkflowPlan{current}}}}}
	record := &WorkflowRecord{SpecHash: config.Fingerprint(step), PlanID: "current"}
	found, err := c.originalWorkflowPlan(current.Key, record)
	// A later attempt uses its own prepared credential identity despite identical desired input.
	if err != nil || found.ID != "current" {
		t.Fatal(found, err)
	}
	record.PlanID = ""
	_, err = c.originalWorkflowPlan(current.Key, record)
	// Legacy state with two possible attempts must not choose by map iteration order.
	if err == nil {
		t.Fatal("ambiguous legacy approval was guessed")
	}
}

// lockRecoveryRunner models clean pre-mutation failures, rotated-secret inspection, and unavailable inspection.
type lockRecoveryRunner struct {
	applyErr    error
	inspectErr  error
	goodSecret  string
	inspectMode workflow.InspectStatus
	applyCalls  int
}

// Plan returns a bounded review payload without performing external work.
func (*lockRecoveryRunner) Plan(context.Context, workflow.Request) (workflow.Prepared, error) {
	return workflow.Prepared{Digest: strings.Repeat("b", 64), Summary: []string{"Provision lock recovery test resource"}, Payload: json.RawMessage(`{"prepared":true}`)}, nil
}

// Apply returns the configured error or succeeds with a deterministic receipt.
func (r *lockRecoveryRunner) Apply(_ context.Context, req workflow.Request, _ string) (workflow.Result, error) {
	r.applyCalls++
	// Return the configured clean or opaque failure when requested by the test.
	if r.applyErr != nil {
		return workflow.Result{}, r.applyErr
	}
	state, _ := json.Marshal(map[string]string{"key": req.Key})
	return workflow.Result{State: state, Outputs: map[string]string{"url": "postgres://app:ok@db.example/app"}}, nil
}

// Inspect verifies outcomes using either the original secret or a rotated current secret.
func (r *lockRecoveryRunner) Inspect(_ context.Context, req workflow.Request) (workflow.Inspection, error) {
	// Simulate packages whose inspection fails or is unavailable after an upgrade.
	if r.inspectErr != nil {
		return workflow.Inspection{}, r.inspectErr
	}
	// Require the updated secret before proving completion or absence when configured.
	if r.goodSecret != "" && req.Secrets["connection"] != r.goodSecret {
		return workflow.Inspection{Status: workflow.Uncertain}, nil
	}
	// Publish a recovered receipt only when completion is independently verified.
	if r.inspectMode == workflow.Completed {
		state, _ := json.Marshal(map[string]string{"key": req.Key})
		return workflow.Inspection{Status: workflow.Completed, Result: &workflow.Result{State: state, Outputs: map[string]string{"url": "postgres://app:ok@db.example/app"}}}, nil
	}
	return workflow.Inspection{Status: r.inspectMode}, nil
}

// lockRecoverySpec builds a single-step deployment workflow bound to one admin secret.
func lockRecoverySpec() model.Project {
	spec := project()
	spec.Workflow = &workflow.Spec{
		Steps:    []workflow.Step{{ID: "database", Package: "postgres", Secrets: map[string]string{"connection": "admin-db"}}},
		Bindings: map[string]string{"DATABASE_URL": "database.url"},
	}
	return spec
}

// TestWorkflowAutoReleaseOnNotStartedApply releases initial reservations when Apply proves zero side effects.
func TestWorkflowAutoReleaseOnNotStartedApply(t *testing.T) {
	dir := t.TempDir()
	runner := &lockRecoveryRunner{applyErr: workflow.NotStartedReason("postgres_create_role_failed_42501", errors.New("private-url"))}
	runtime := &recordingRuntime{}
	c := newTestController(t, dir, runtime, nil)
	c.opts.Packages = runner
	// Close the controller writer before temporary directory cleanup.
	t.Cleanup(func() { closeController(t, c) })
	_, _ = call(t, c, true, "PUT", "/v1/secrets/admin-db", map[string]any{"value": "bad-url", "requestId": "s1"}, "")
	spec := lockRecoverySpec()
	status, plan := call(t, c, true, "POST", "/v1/plans", map[string]any{"spec": spec}, "")
	failedOp := resourceApply(t, c, plan, "not-started")
	errMsg, _ := failedOp["error"].(map[string]any)["message"].(string)
	// Clean pre-mutation failure must fail the deploy with its static reason code and zero private leakage.
	if status != 200 || failedOp["status"] != "failed" || !strings.Contains(errMsg, "postgres_create_role_failed_42501") || strings.Contains(errMsg, "private-url") {
		t.Fatal("expected clean pre-mutation deploy failure with static reason", status, failedOp)
	}
	// Auto-release must remove the uncertain reservation so retries are not deadlocked.
	if c.state.WorkflowRecords[c.state.WorkflowNamespace+"/sample/database"] != nil {
		t.Fatal("uncertain workflow record remained locked after ErrNotStarted")
	}
	runner.applyErr = nil
	status, nextPlan := call(t, c, true, "POST", "/v1/plans", map[string]any{"spec": spec}, "")
	// Fixing configuration and retrying must succeed immediately without manual reconciliation.
	if status != 200 || resourceApply(t, c, nextPlan, "retry-ok")["status"] != "succeeded" || runtime.values["DATABASE_URL"] == "" {
		t.Fatal("retry after ErrNotStarted failed", status, nextPlan)
	}
}

// inspectLockStep queries GET /v1/workflows/sample/database and verifies status and secret redaction.
func inspectLockStep(t *testing.T, c *Controller, expected workflow.InspectStatus) map[string]any {
	t.Helper()
	status, review := call(t, c, true, "GET", "/v1/workflows/sample/database", nil, "")
	// Inspection must return the expected status without exposing private values.
	if status != 200 || review["status"] != string(expected) {
		t.Fatal(status, review)
	}
	raw, _ := json.Marshal(review)
	// Never expose admin connection URLs or private diagnostics in public inspection reviews.
	for _, secret := range []string{"bad-url", "good-url", "url-1", "opaque apply crash"} {
		// Check each private sentinel independently.
		if strings.Contains(string(raw), secret) {
			t.Fatal("inspection leaked private value:", secret)
		}
	}
	return review
}

// TestWorkflowInspectCurrentSecretsFallback retries read-only inspection with rotated secrets when needed.
func TestWorkflowInspectCurrentSecretsFallback(t *testing.T) {
	dir := t.TempDir()
	runner := &lockRecoveryRunner{applyErr: errors.New("opaque apply crash"), goodSecret: "good-url", inspectMode: workflow.NotStarted}
	c := newTestController(t, dir, &recordingRuntime{}, nil)
	c.opts.Packages = runner
	// Close the controller writer before temporary directory cleanup.
	t.Cleanup(func() { closeController(t, c) })
	_, _ = call(t, c, true, "PUT", "/v1/secrets/admin-db", map[string]any{"value": "bad-url", "requestId": "s1"}, "")
	spec := lockRecoverySpec()
	status, plan := call(t, c, true, "POST", "/v1/plans", map[string]any{"spec": spec}, "")
	// Opaque crash leaves an uncertain marker for operator inspection.
	if status != 200 || resourceApply(t, c, plan, "opaque-crash")["status"] != "failed" {
		t.Fatal("expected uncertain failure", status, plan)
	}
	// Before rotating the secret, inspection stays uncertain.
	inspectLockStep(t, c, workflow.Uncertain)
	// Rotate the referenced secret to a working credential and inspect again.
	_, _ = call(t, c, true, "PUT", "/v1/secrets/admin-db", map[string]any{"value": "good-url", "requestId": "s2"}, "")
	review := inspectLockStep(t, c, workflow.NotStarted)
	status, result := reconcileRecovery(t, c, review, true)
	// Verified absence via current secret lets normal reconciliation clear the lock.
	if status != 200 || c.state.WorkflowRecords[c.state.WorkflowNamespace+"/sample/database"] != nil {
		t.Fatal("reconcile after current-secret inspect failed", status, result)
	}
}

// TestWorkflowReconcileDecisionRetry clears stuck or uninspectable locks while refusing verified completed steps.
func TestWorkflowReconcileDecisionRetry(t *testing.T) {
	dir := t.TempDir()
	runner := &lockRecoveryRunner{applyErr: errors.New("opaque apply crash"), inspectErr: errors.New("package changed after approval")}
	c := newTestController(t, dir, &recordingRuntime{}, nil)
	c.opts.Packages = runner
	// Close the controller writer before temporary directory cleanup.
	t.Cleanup(func() { closeController(t, c) })
	_, _ = call(t, c, true, "PUT", "/v1/secrets/admin-db", map[string]any{"value": "url-1", "requestId": "s1"}, "")
	spec := lockRecoverySpec()
	_, plan := call(t, c, true, "POST", "/v1/plans", map[string]any{"spec": spec}, "")
	// Establish an uncertain step whose package inspection is unavailable.
	if resourceApply(t, c, plan, "stuck")["status"] != "failed" {
		t.Fatal("expected stuck uncertain step")
	}
	review := inspectLockStep(t, c, workflow.Uncertain)
	// Unavailable inspection must degrade safely to uncertain with an explanatory note.
	if review["note"] == "" {
		t.Fatal("expected unavailable inspection note", review)
	}
	status, denied := call(t, c, true, "POST", "/v1/workflows/sample/database", map[string]any{"approved": true, "fingerprint": review["fingerprint"], "decision": "complete"}, "")
	// Invalid decisions must be rejected.
	if status == 200 || code(denied) != "INVALID_REQUEST" {
		t.Fatal("accepted invalid decision", status, denied)
	}
	runner.inspectErr = nil
	runner.inspectMode = workflow.Completed
	completedReview := inspectLockStep(t, c, workflow.Completed)
	status, denied = call(t, c, true, "POST", "/v1/workflows/sample/database", map[string]any{"approved": true, "fingerprint": completedReview["fingerprint"], "decision": "retry"}, "")
	// When inspection proves Completed, --decision retry must be refused to avoid discarding owned resources.
	if status == 200 || code(denied) != "WORKFLOW_RECOVERY" {
		t.Fatal("allowed retry reset on completed step", status, denied)
	}
	runner.inspectErr = errors.New("package changed after approval")
	review = inspectLockStep(t, c, workflow.Uncertain)
	status, cleared := call(t, c, true, "POST", "/v1/workflows/sample/database", map[string]any{"approved": true, "fingerprint": review["fingerprint"], "decision": "retry"}, "")
	// When inspection is unavailable or uncertain, approved --decision retry clears the lock cleanly.
	if status != 200 || cleared["decision"] != "retry" || c.state.WorkflowRecords[c.state.WorkflowNamespace+"/sample/database"] != nil {
		t.Fatal("failed to clear uncertain lock with decision retry", status, cleared)
	}
}
