package workflowrun_test

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hostlier/internal/store"
	"hostlier/internal/workflowrun"
	"hostlier/pkg/workflowkit"
)

type inProcessExecutor struct {
	program  *workflowkit.Program
	attempts atomic.Int32
	cleanups atomic.Int32
}

func (e *inProcessExecutor) Prepare(context.Context, workflowrun.Run) error { return nil }
func (e *inProcessExecutor) Release(workflowrun.Run) error                  { return nil }
func (e *inProcessExecutor) Cleanup(context.Context, workflowrun.Run) error {
	e.cleanups.Add(1)
	return nil
}
func (e *inProcessExecutor) Execute(ctx context.Context, _ workflowrun.Run, input io.Reader, output io.Writer) error {
	e.attempts.Add(1)
	return e.program.Serve(ctx, input, output)
}

// TestDurableSleepReleasesPodAndReplays verifies workflowkit.Sleep suspends, cleans up the pod, and resumes on wake.
func TestDurableSleepReleasesPodAndReplays(t *testing.T) {
	var firstCalls, secondCalls atomic.Int32
	program, err := workflowkit.BuildWorkflow(workflowkit.Definition{
		Name: "timed-sync", Version: "v1",
		Activities: map[string]workflowkit.Activity{
			"before": {
				ResumeSafe: true,
				Run: func(_ *workflowkit.ActivityContext, _ json.RawMessage) (any, error) {
					return map[string]int32{"step": firstCalls.Add(1)}, nil
				},
			},
			"after": {
				ResumeSafe: true,
				Run: func(_ *workflowkit.ActivityContext, _ json.RawMessage) (any, error) {
					return map[string]int32{"step": secondCalls.Add(1)}, nil
				},
			},
		},
		Run: func(ctx *workflowkit.Context, _ json.RawMessage) (any, error) {
			first, err := workflowkit.Execute[map[string]any, map[string]int](ctx, "before", "before", map[string]any{})
			if err != nil {
				return nil, err
			}
			if err := workflowkit.Sleep(ctx, "cooldown", 150*time.Millisecond); err != nil {
				return nil, err
			}
			second, err := workflowkit.Execute[map[string]any, map[string]int](ctx, "after", "after", map[string]any{})
			if err != nil {
				return nil, err
			}
			return map[string]int{"before": first["step"], "after": second["step"]}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	journal, err := store.Open(t.TempDir(), &map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { journal.Close() })
	exec := &inProcessExecutor{program: program}
	runner, err := workflowrun.New(context.Background(), journal, exec, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runner.Close)

	run, err := runner.Start(context.Background(), "owner", workflowrun.Start{
		RequestID: "sleep-1", Package: "timed-sync", Digest: strings.Repeat("a", 64), Input: json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		current, err := runner.Get(run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.Status == "succeeded" {
			if firstCalls.Load() != 1 || secondCalls.Load() != 1 {
				t.Fatalf("expected each activity once, got before=%d after=%d", firstCalls.Load(), secondCalls.Load())
			}
			if exec.attempts.Load() < 2 || exec.cleanups.Load() < 2 {
				t.Fatalf("expected pod release during sleep: attempts=%d cleanups=%d", exec.attempts.Load(), exec.cleanups.Load())
			}
			events, err := runner.History(run.ID, 0)
			if err != nil {
				t.Fatal(err)
			}
			var scheduled, fired bool
			for _, ev := range events {
				if ev.Kind == "timer-scheduled" {
					scheduled = true
				}
				if ev.Kind == "timer-fired" {
					fired = true
				}
			}
			if !scheduled || !fired {
				t.Fatalf("expected timer-scheduled and timer-fired events, got %+v", events)
			}
			return
		}
		if current.Status == "failed" || current.Status == "blocked" {
			t.Fatalf("workflow failed unexpectedly: %+v", current)
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("timed out waiting for sleeping workflow to finish")
}
