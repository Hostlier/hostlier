package workflowrun_test

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hostlier/internal/store"
	"hostlier/internal/workflowrun"
)

// processExecutor uses a real built Go program to test protocol durability independently of Kubernetes.
type processExecutor struct {
	binary, root string
	releases     atomic.Int32
	cleanups     atomic.Int32
}

// Prepare is inert because the test fixture was already built into an immutable temporary directory.
func (p *processExecutor) Prepare(context.Context, workflowrun.Run) error { return nil }

// Execute gives each process its own scratch directory, matching the pod's emptyDir lifetime.
func (p *processExecutor) Execute(ctx context.Context, run workflowrun.Run, input io.Reader, output io.Writer) error {
	directory := filepath.Join(p.root, run.ID)
	// Each worker receives isolated scratch storage before process creation.
	if err := os.MkdirAll(directory, 0700); err != nil {
		return err
	}
	command := exec.CommandContext(ctx, p.binary)
	command.Env = []string{"TMPDIR=" + directory, "PATH=/usr/bin:/bin"}
	command.Stdin, command.Stdout = input, output
	return command.Run()
}

// Cleanup confirms that transient state is removed while journal state remains untouched.
func (p *processExecutor) Cleanup(ctx context.Context, run workflowrun.Run) error {
	p.cleanups.Add(1)
	return os.RemoveAll(filepath.Join(p.root, run.ID))
}

// Release counts removal of recovery artifacts only after terminal completion.
func (p *processExecutor) Release(workflowrun.Run) error { p.releases.Add(1); return nil }

// fixture builds the public SDK into an actual executable instead of mocking checkpoint messages.
func fixture(t *testing.T) (*store.Store, *processExecutor, string) {
	t.Helper()
	root := t.TempDir()
	binary := filepath.Join(root, "worker")
	command := exec.Command("go", "build", "-o", binary, "./testdata/checkpoint")
	// Build failures must remain distinguishable from protocol failures.
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build worker: %v %s", err, output)
	}
	state := filepath.Join(root, "state")
	journal, err := store.Open(state, &map[string]any{})
	// A real durable store is required for all recovery assertions.
	if err != nil {
		t.Fatal(err)
	}
	// Release the writer lock after the test's scheduler has stopped.
	t.Cleanup(func() { journal.Close() })
	return journal, &processExecutor{binary: binary, root: filepath.Join(root, "pods")}, root
}

// engine opens the bounded scheduler and registers orderly shutdown.
func engine(t *testing.T, journal *store.Store, executor *processExecutor) *workflowrun.Engine {
	t.Helper()
	runner, err := workflowrun.New(context.Background(), journal, executor, 2)
	// Fixture startup must complete before admitting work.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runner.Close)
	return runner
}

// start submits one stable fixture request.
func start(t *testing.T, runner *workflowrun.Engine, root, mode string) workflowrun.Run {
	t.Helper()
	input, _ := json.Marshal(map[string]string{"mode": mode, "marker": filepath.Join(root, "effects")})
	run, err := runner.Start(context.Background(), "owner", workflowrun.Start{RequestID: "request", Package: "fixture", Digest: strings.Repeat("a", 64), Input: input})
	// Retain the accepted identity for later recovery assertions.
	if err != nil {
		t.Fatal(err)
	}
	return run
}

// waitStatus bounds asynchronous checks and reports the last durable state on failure.
func waitStatus(t *testing.T, runner *workflowrun.Engine, id, status string) workflowrun.Run {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	var run workflowrun.Run
	// Poll durable state until the expected lifecycle transition appears.
	for time.Now().Before(deadline) {
		var err error
		run, err = runner.Get(id)
		// A journal read failure is not an unfinished transition.
		if err != nil {
			t.Fatal(err)
		}
		// Return only the exact requested durable state.
		if run.Status == status {
			return run
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("wanted %s, got %+v", status, run)
	return run
}

// TestCheckpointResumeAndHistory verifies completed effects, restored progress, cleanup and private history.
func TestCheckpointResumeAndHistory(t *testing.T) {
	journal, executor, root := fixture(t)
	runner := engine(t, journal, executor)
	run := start(t, runner, root, "fail")
	waitStatus(t, runner, run.ID, "failed")
	// Failure must release scratch while retaining recovery state.
	if _, err := os.Stat(filepath.Join(executor.root, run.ID)); !os.IsNotExist(err) {
		t.Fatal("failed pod scratch survived cleanup", err)
	}
	// Explicit resume should accept this checkpoint-safe activity.
	if _, err := runner.Change(run.ID, "resume"); err != nil {
		t.Fatal(err)
	}
	completed := waitStatus(t, runner, run.ID, "succeeded")
	assertRecovered(t, journal, executor, root, completed)
}

// assertRecovered checks outcomes rather than mirroring the scheduler implementation.
func assertRecovered(t *testing.T, journal *store.Store, executor *processExecutor, root string, run workflowrun.Run) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "effects"))
	// Replay must reuse the completed seed effect without invoking it again.
	if err != nil || string(data) != "seed\n" {
		t.Fatal("completed side effect replayed", string(data), err)
	}
	var result struct{ Next int }
	// The replacement activity must restore the acknowledged offset.
	if json.Unmarshal(run.Result, &result) != nil || result.Next != 3 {
		t.Fatal("checkpoint was not restored", string(run.Result))
	}
	// Code pins survive failure and are released once after success.
	if executor.releases.Load() != 1 || executor.cleanups.Load() < 2 {
		t.Fatal("resource lifetime mismatch")
	}
	assertPrivateHistory(t, journal, root, run.ID)
}

// assertPrivateHistory checks portable replay and encryption independently of execution results.
func assertPrivateHistory(t *testing.T, journal *store.Store, root, id string) {
	t.Helper()
	history, err := journal.WorkflowHistory(id, 0, 1000)
	// Read the complete retained fixture history for portable export.
	if err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	encoder := json.NewEncoder(&output)
	// Encode every durable event in its original sequence.
	for _, event := range history {
		// Export encoding must not silently omit an event.
		if err := encoder.Encode(event); err != nil {
			t.Fatal(err)
		}
	}
	seen := 0
	// Playback must deliver every event exactly once to the observer.
	if err := workflowrun.Playback(strings.NewReader(output.String()), func(workflowrun.Event) error { seen++; return nil }); err != nil || seen != len(history) {
		t.Fatal("history playback failed", err)
	}
	database, err := os.ReadFile(filepath.Join(root, "state", "state.db"))
	// Raw SQLite bytes must not expose private diagnostic or effect data.
	if err != nil || strings.Contains(string(database), "private fixture failure") || strings.Contains(string(database), "seed\\n") {
		t.Fatal("plaintext workflow data reached SQLite", err)
	}
}

// TestLostProcessRestoresCheckpoint verifies automatic recovery only for an explicitly safe activity.
func TestLostProcessRestoresCheckpoint(t *testing.T) {
	journal, executor, root := fixture(t)
	runner := engine(t, journal, executor)
	run := start(t, runner, root, "crash")
	completed := waitStatus(t, runner, run.ID, "succeeded")
	assertRecovered(t, journal, executor, root, completed)
}

// TestUnsafeInterruptedActivityRemainsBlocked prevents duplicate external effects after response loss.
func TestUnsafeInterruptedActivityRemainsBlocked(t *testing.T) {
	journal, executor, root := fixture(t)
	runner := engine(t, journal, executor)
	run := start(t, runner, root, "unsafe")
	blocked := waitStatus(t, runner, run.ID, "blocked")
	// An uncertain unsafe activity must stop after its original attempt.
	if blocked.Attempt != 1 {
		t.Fatal("unsafe activity was retried")
	}
	// Manual resume cannot override an activity's unsafe retry contract.
	if _, err := runner.Change(run.ID, "resume"); err == nil {
		t.Fatal("operator request bypassed activity recovery contract")
	}
	// Cancellation remains available to release retained recovery code.
	if _, err := runner.Change(run.ID, "cancel"); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, runner, run.ID, "cancelled")
}

// TestControllerRestartResumesAcknowledgedCheckpoint reopens the actual on-disk journal.
func TestControllerRestartResumesAcknowledgedCheckpoint(t *testing.T) {
	journal, executor, root := fixture(t)
	runner := engine(t, journal, executor)
	run := start(t, runner, root, "wait")
	waitCheckpoint(t, journal, run.ID)
	runner.Close()
	// Close the original writer before opening a fresh controller store.
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(filepath.Join(root, "state"), &map[string]any{})
	// Recovery must use persisted state rather than the original in-memory engine.
	if err != nil {
		t.Fatal(err)
	}
	// Release the restarted writer after its engine has shut down.
	t.Cleanup(func() { reopened.Close() })
	recovered := engine(t, reopened, executor)
	completed := waitStatus(t, recovered, run.ID, "succeeded")
	assertRecovered(t, reopened, executor, root, completed)
}

// waitCheckpoint observes a committed checkpoint before interrupting its process.
func waitCheckpoint(t *testing.T, journal *store.Store, id string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	// Wait for acknowledged progress before simulating a controller restart.
	for time.Now().Before(deadline) {
		step, err := journal.WorkflowStep(id, 1)
		// Storage errors cannot masquerade as an unacknowledged checkpoint.
		if err != nil {
			t.Fatal(err)
		}
		// Observe the exact saved offset before interrupting the worker.
		if step != nil && string(step.Checkpoint) == "2" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("checkpoint was never acknowledged")
}
