package workflowrun_test

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"hostlier/internal/store"
	"hostlier/internal/workflowrun"
	"hostlier/pkg/workflowkit"
)

// scriptedExecutor drives raw protocol frames directly against the real workflow Engine.
type scriptedExecutor struct {
	run func(ctx context.Context, run workflowrun.Run, input io.Reader, output io.Writer) error
}

// Prepare is a no-op for in-process protocol scripts.
func (s *scriptedExecutor) Prepare(context.Context, workflowrun.Run) error { return nil }

// Execute delegates to the test script over the Engine's real OS pipes.
func (s *scriptedExecutor) Execute(ctx context.Context, run workflowrun.Run, input io.Reader, output io.Writer) error {
	return s.run(ctx, run, input, output)
}

// Cleanup is a no-op for in-process protocol scripts.
func (s *scriptedExecutor) Cleanup(context.Context, workflowrun.Run) error { return nil }

// Release is a no-op for in-process protocol scripts.
func (s *scriptedExecutor) Release(workflowrun.Run) error { return nil }

// scriptedEngine opens a real durable store and workflow Engine backed by a scripted worker.
func scriptedEngine(t *testing.T, fn func(context.Context, workflowrun.Run, io.Reader, io.Writer) error) *workflowrun.Engine {
	t.Helper()
	journal, err := store.Open(filepath.Join(t.TempDir(), "state"), &map[string]any{})
	// A real SQLite journal validates revision fencing and durable worker-ready events.
	if err != nil {
		t.Fatal(err)
	}
	// Close the store after the Engine has stopped.
	t.Cleanup(func() { journal.Close() })
	runner, err := workflowrun.New(context.Background(), journal, &scriptedExecutor{run: fn}, 1)
	// Scheduler startup must succeed before submitting scripted runs.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runner.Close)
	return runner
}

// runDuplicateHelloScript emits two identical hellos before reading ready, then finishes cleanly.
func runDuplicateHelloScript(_ context.Context, _ workflowrun.Run, input io.Reader, output io.Writer) error {
	wire := workflowkit.NewWire(input, output)
	var start, ready, saved workflowkit.Reply
	// Read the controller's initial start frame before sending back-to-back hello frames.
	if err := wire.Read(&start); err != nil {
		return err
	}
	hello := workflowkit.Message{Kind: "hello", Name: "dup-hello", Version: "v1"}
	// Emit two identical hellos before reading ready to simulate an in-flight retry during controller load.
	if err := wire.Write(hello); err != nil || wire.Write(hello) != nil {
		return io.ErrShortWrite
	}
	// Expect exactly one ready reply from the controller before publishing finished.
	if err := wire.Read(&ready); err != nil || ready.Action != "ready" {
		return io.ErrUnexpectedEOF
	}
	// Send finished immediately; any extra ready reply from the controller would desync saved below.
	if err := wire.Write(workflowkit.Message{Kind: "finished", Data: json.RawMessage(`{"ok":true}`)}); err != nil {
		return err
	}
	// The next reply must be saved for finished, proving duplicate hello emitted no stray ready frame.
	if err := wire.Read(&saved); err != nil || saved.Action != "saved" {
		return io.ErrUnexpectedEOF
	}
	return nil
}

// TestDuplicatePreActivityHelloIsAbsorbedWithoutDesync ensures duplicate handshake retries never desync replies.
func TestDuplicatePreActivityHelloIsAbsorbedWithoutDesync(t *testing.T) {
	runner := scriptedEngine(t, runDuplicateHelloScript)
	run, err := runner.Start(context.Background(), "owner", workflowrun.Start{
		RequestID: "dup-hello-1", Package: "dup-hello", Digest: strings.Repeat("a", 64), Input: json.RawMessage(`{}`),
	})
	// Submission must succeed before waiting for scripted completion.
	if err != nil {
		t.Fatal(err)
	}
	completed := waitStatus(t, runner, run.ID, "succeeded")
	// Run must succeed on Attempt 1 with zero recoveries and intact output.
	if completed.Attempt != 1 || completed.Recoveries != 0 || string(completed.Result) != `{"ok":true}` {
		t.Fatalf("unexpected completed run: %+v", completed)
	}
}

// runMismatchedHelloScript sends a valid hello followed by a mismatched version to test conflict fencing.
func runMismatchedHelloScript(_ context.Context, _ workflowrun.Run, input io.Reader, output io.Writer) error {
	wire := workflowkit.NewWire(input, output)
	var start, ready, rejected workflowkit.Reply
	// Consume start before driving the invalid duplicate hello sequence.
	if err := wire.Read(&start); err != nil {
		return err
	}
	// Establish the authored workflow identity first.
	if err := wire.Write(workflowkit.Message{Kind: "hello", Name: "strict-hello", Version: "v1"}); err != nil {
		return err
	}
	// Consume the initial ready reply before sending a conflicting second hello.
	if err := wire.Read(&ready); err != nil {
		return err
	}
	// A second hello with a different version must still be rejected as ErrConflict.
	if err := wire.Write(workflowkit.Message{Kind: "hello", Name: "strict-hello", Version: "v2"}); err != nil {
		return err
	}
	_ = wire.Read(&rejected)
	return nil
}

// TestMismatchedOrPostActivityDuplicateHelloRejected preserves strict conflict fencing for invalid hellos.
func TestMismatchedOrPostActivityDuplicateHelloRejected(t *testing.T) {
	runner := scriptedEngine(t, runMismatchedHelloScript)
	run, err := runner.Start(context.Background(), "owner", workflowrun.Start{
		RequestID: "bad-hello-1", Package: "strict-hello", Digest: strings.Repeat("b", 64), Input: json.RawMessage(`{}`),
	})
	// Submission must succeed before asserting the blocked conflict state.
	if err != nil {
		t.Fatal(err)
	}
	blocked := waitStatus(t, runner, run.ID, "blocked")
	// Mismatched duplicate hello must surface WORKFLOW_NONDETERMINISTIC instead of retrying.
	if blocked.Code != "WORKFLOW_NONDETERMINISTIC" {
		t.Fatalf("expected WORKFLOW_NONDETERMINISTIC, got %+v", blocked)
	}
}
