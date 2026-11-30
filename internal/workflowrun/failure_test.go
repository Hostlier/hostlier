package workflowrun_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"hostlier/internal/workflowrun"
)

// unavailableJournal simulates a disk failure precisely at an activity's checkpoint boundary.
type unavailableJournal struct {
	workflowrun.Journal
	triggered atomic.Bool
	restored  atomic.Bool
}

// CommitWorkflow withholds every acknowledgement until the test restores the durable store.
func (j *unavailableJournal) CommitWorkflow(run *workflowrun.Run, step *workflowrun.Step, event workflowrun.Event) error {
	// The first checkpoint arms the failure, leaving the already-started effect uncertain.
	if event.Kind == "checkpoint" {
		j.triggered.Store(true)
	}
	// Terminal writes fail too, exercising cleanup without a durable terminal receipt.
	if j.triggered.Load() && !j.restored.Load() {
		return errors.New("fixture disk unavailable")
	}
	return j.Journal.CommitWorkflow(run, step, event)
}

// TestWorkflowJournalFailureStillCleansPod prevents unavailable storage from stranding private resources.
func TestWorkflowJournalFailureStillCleansPod(t *testing.T) {
	journal, executor, root := fixture(t)
	failing := &unavailableJournal{Journal: journal}
	runner, err := workflowrun.New(context.Background(), failing, executor, 1)
	// The initial healthy journal must permit normal scheduler startup.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runner.Close)
	run := start(t, runner, root, "fail")
	deadline := time.Now().Add(10 * time.Second)
	// Wait for physical cleanup even though the terminal journal write was rejected.
	for executor.cleanups.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	// A failed acknowledgement must close the process and remove its scratch directory.
	if executor.cleanups.Load() == 0 {
		t.Fatal("database failure stranded worker")
	}
	// Cleanup counts precede removal, so join the active worker before inspecting its filesystem.
	runner.Close()
	// Physical cleanup must survive the rejected terminal journal write.
	if _, err := os.Stat(filepath.Join(executor.root, run.ID)); !os.IsNotExist(err) {
		t.Fatal("scratch survived", err)
	}
	step, err := journal.WorkflowStep(run.ID, 1)
	// The previously started activity must remain visible despite storage failure.
	if err != nil {
		t.Fatal(err)
	}
	// A rejected checkpoint must not become progress after restart.
	if step == nil || len(step.Checkpoint) != 0 {
		t.Fatal("unacknowledged checkpoint retained", err)
	}
	failing.restored.Store(true)
	restarted := engine(t, journal, executor)
	completed := waitStatus(t, restarted, run.ID, "succeeded")
	assertInitialRecovery(t, completed)
}

// assertInitialRecovery distinguishes acknowledged progress from a rejected checkpoint write.
func assertInitialRecovery(t *testing.T, completed workflowrun.Run) {
	t.Helper()
	var result struct{ Next int }
	// No checkpoint was committed, so the explicitly safe activity resumes from its initial state.
	if json.Unmarshal(completed.Result, &result) != nil || result.Next != 1 {
		t.Fatal("uncommitted progress replayed", string(completed.Result))
	}
}

// TestWorkflowCancellationRevokesRunningActivity verifies pod cleanup and retained checkpoint history.
func TestWorkflowCancellationRevokesRunningActivity(t *testing.T) {
	journal, executor, root := fixture(t)
	runner := engine(t, journal, executor)
	run := start(t, runner, root, "wait")
	waitCheckpoint(t, journal, run.ID)
	// Cancellation must interrupt the process instead of waiting for its activity to return.
	if _, err := runner.Change(run.ID, "cancel"); err != nil {
		t.Fatal(err)
	}
	completed := waitStatus(t, runner, run.ID, "cancelled")
	// Revoked work cannot be replayed into an additional pod attempt.
	if completed.Attempt != 1 || executor.releases.Load() != 1 {
		t.Fatal("cancelled work retained authority", completed)
	}
	// Idempotent cancellation remains available after all transient artifacts are removed.
	if _, err := runner.Change(run.ID, "cancel"); err != nil {
		t.Fatal(err)
	}
	// A terminal cancellation cannot be undone by the resume endpoint.
	if _, err := runner.Change(run.ID, "resume"); err == nil {
		t.Fatal("cancelled run resumed")
	}
}

// TestWorkflowRejectsChangedReplayInput prevents nondeterministic orchestration from repeating effects.
func TestWorkflowRejectsChangedReplayInput(t *testing.T) {
	journal, executor, root := fixture(t)
	runner := engine(t, journal, executor)
	run := start(t, runner, root, "diverge")
	blocked := waitStatus(t, runner, run.ID, "blocked")
	// A replay mismatch needs diagnosis rather than an automatic retry loop.
	if blocked.Code != "WORKFLOW_NONDETERMINISTIC" {
		t.Fatal("replay mismatch lost", blocked)
	}
	data, err := os.ReadFile(filepath.Join(root, "effects"))
	// The original completed side effect must remain the only externally visible execution.
	if err != nil || string(data) != "seed\n" {
		t.Fatal("replay performed an effect", string(data), err)
	}
}

// TestWorkflowRequestIdentityIsImmutable verifies retries use the same code, input and limits.
func TestWorkflowRequestIdentityIsImmutable(t *testing.T) {
	journal, executor, root := fixture(t)
	runner := engine(t, journal, executor)
	run := start(t, runner, root, "wait")
	prior, err := runner.Start(context.Background(), "owner", run.Request)
	// Retrying an accepted request returns its existing receipt instead of starting another run.
	if err != nil || prior.ID != run.ID {
		t.Fatal("retry changed identity", err)
	}
	changed := run.Request
	changed.Input = json.RawMessage(`{"mode":"different"}`)
	// A caller cannot silently replace input under an already approved identity.
	if _, err := runner.Start(context.Background(), "owner", changed); !errors.Is(err, workflowrun.ErrConflict) {
		t.Fatal("changed request accepted", err)
	}
	// Bound fixture lifetime without leaving a sleeping worker during test shutdown.
	if _, err := runner.Change(run.ID, "cancel"); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, runner, run.ID, "cancelled")
}
