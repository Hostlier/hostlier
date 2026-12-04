package workflowrun_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hostlier/internal/store"
	"hostlier/internal/workflowrun"
	"hostlier/pkg/workflowkit"
)

// TestSleepUntilReleasesPodAndWakesAtTimestamp verifies wall-clock durable timers.
func TestSleepUntilReleasesPodAndWakesAtTimestamp(t *testing.T) {
	var targetNs atomic.Int64
	program, err := workflowkit.BuildWorkflow(workflowkit.Definition{
		Name: "wall-timer", Version: "v1",
		Run: func(ctx *workflowkit.Context, _ json.RawMessage) (any, error) {
			if err := workflowkit.SleepUntil(ctx, "until", time.Unix(0, targetNs.Load())); err != nil {
				return nil, err
			}
			return map[string]bool{"woke": true}, nil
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

	// Compute wakeTarget after store.Open/New so SQLite setup under -race cannot consume the sleep window.
	targetNs.Store(time.Now().Add(500 * time.Millisecond).UnixNano())
	run, err := runner.Start(context.Background(), "owner", workflowrun.Start{
		RequestID: "until-1", Package: "wall-timer", Digest: strings.Repeat("b", 64), Input: json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	finished, err := runner.WaitForCompletion(waitCtx, run.ID)
	if err != nil || finished.Status != "succeeded" {
		t.Fatalf("unexpected completion: %+v err=%v", finished, err)
	}
	if exec.attempts.Load() < 2 || exec.cleanups.Load() < 2 {
		t.Fatalf("expected pod release during SleepUntil: attempts=%d cleanups=%d", exec.attempts.Load(), exec.cleanups.Load())
	}
}

// TestWaitForSignalReleasesPodAndResumesOnDelivery verifies external signal waking and replay.
func TestWaitForSignalReleasesPodAndResumesOnDelivery(t *testing.T) {
	var stepCalls atomic.Int32
	program, err := workflowkit.BuildWorkflow(workflowkit.Definition{
		Name: "approval-flow", Version: "v1",
		Activities: map[string]workflowkit.Activity{
			"prepare": {
				ResumeSafe: true,
				Run: func(_ *workflowkit.ActivityContext, _ json.RawMessage) (any, error) {
					return map[string]int32{"prepared": stepCalls.Add(1)}, nil
				},
			},
		},
		Run: func(ctx *workflowkit.Context, _ json.RawMessage) (any, error) {
			if _, err := workflowkit.Execute[map[string]any, map[string]int](ctx, "prep", "prepare", map[string]any{}); err != nil {
				return nil, err
			}
			sig, err := workflowkit.WaitForSignal[map[string]string](ctx, "wait-approve", "approved", 30*time.Second)
			if err != nil {
				return nil, err
			}
			return map[string]any{"approver": sig["by"], "prepCalls": stepCalls.Load()}, nil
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
		RequestID: "sig-1", Package: "approval-flow", Digest: strings.Repeat("c", 64), Input: json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	// Wait until the run pauses in waiting status and releases its pod.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := runner.Get(run.ID)
		if cur.Status == "waiting" && cur.WaitingSignal == "approved" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cur, err := runner.Get(run.ID)
	if err != nil || cur.Status != "waiting" || cur.WaitingSignal != "approved" {
		t.Fatalf("expected waiting on approved, got %+v err=%v", cur, err)
	}

	// Deliver external signal and wait synchronously for completion.
	if _, err := runner.Signal(run.ID, "approved", json.RawMessage(`{"by":"ada"}`)); err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	finished, err := runner.WaitForCompletion(waitCtx, run.ID)
	if err != nil || finished.Status != "succeeded" {
		t.Fatalf("expected succeeded after signal, got %+v err=%v", finished, err)
	}
	var out map[string]any
	if err := json.Unmarshal(finished.Result, &out); err != nil || out["approver"] != "ada" || stepCalls.Load() != 1 {
		t.Fatalf("unexpected signal output %s calls=%d err=%v", finished.Result, stepCalls.Load(), err)
	}
}

// TestWaitForSignalTimeout verifies durable timeout handling when no signal arrives.
func TestWaitForSignalTimeout(t *testing.T) {
	program, err := workflowkit.BuildWorkflow(workflowkit.Definition{
		Name: "timeout-flow", Version: "v1",
		Run: func(ctx *workflowkit.Context, _ json.RawMessage) (any, error) {
			_, err := workflowkit.WaitForSignal[map[string]any](ctx, "wait-hook", "webhook", 120*time.Millisecond)
			if errors.Is(err, workflowkit.ErrSignalTimeout) {
				return map[string]bool{"timedOut": true}, nil
			}
			return nil, err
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
		RequestID: "sig-timeout-1", Package: "timeout-flow", Digest: strings.Repeat("d", 64), Input: json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	finished, err := runner.WaitForCompletion(waitCtx, run.ID)
	if err != nil || finished.Status != "succeeded" {
		t.Fatalf("expected timeout branch to succeed, got %+v err=%v", finished, err)
	}
	if !strings.Contains(string(finished.Result), `"timedOut":true`) {
		t.Fatalf("unexpected result: %s", finished.Result)
	}
}
