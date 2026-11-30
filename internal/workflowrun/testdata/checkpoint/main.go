// Command checkpoint exercises real worker pipes, durable checkpoints and interrupted processes.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"hostlier/pkg/workflowkit"
)

// input controls only this fixture's failure mode and externally observable completed effect.
type input struct {
	Mode   string `json:"mode"`
	Marker string `json:"marker"`
}

// main serves exactly one private worker invocation.
func main() {
	program, err := workflowkit.BuildWorkflow(workflowkit.Definition{Name: "checkpoint-fixture", Version: "v1", Run: run, Activities: map[string]workflowkit.Activity{
		"seed": {Run: seed}, "batch": {ResumeSafe: true, Run: batch}, "unsafe": {Run: batch},
	}})
	// Invalid fixture declarations must fail before opening the protocol.
	if err != nil {
		panic(err)
	}
	// Propagate failed activity execution through the real process exit status.
	if program.Serve(context.Background(), os.Stdin, os.Stdout) != nil {
		os.Exit(1)
	}
}

// run combines a once-only completed effect with an explicitly checkpointed activity.
func run(ctx *workflowkit.Context, raw json.RawMessage) (any, error) {
	var in input
	// Decode the fixture's selected failure mode before orchestration.
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	// This deliberately invalid orchestrator demonstrates detection of changed activity inputs.
	if in.Mode == "diverge" {
		// Reading external state in orchestration makes the second replay disagree with history.
		if _, err := os.Stat(in.Marker); err == nil {
			in.Mode = "changed"
		}
	}
	value, err := workflowkit.Execute[input, string](ctx, "seed", "seed", in)
	// A failed seed cannot permit the dependent batch to run.
	if err != nil {
		return nil, err
	}
	name := "batch"
	// Use the same activity code with an explicitly unsafe recovery declaration.
	if in.Mode == "unsafe" {
		name = "unsafe"
	}
	result, err := workflowkit.Execute[input, int](ctx, "batch", name, in)
	return map[string]any{"seed": value, "next": result}, err
}

// seed records an effect that must never be repeated by workflow replay.
func seed(ctx *workflowkit.ActivityContext, raw json.RawMessage) (any, error) {
	var in input
	// Resolve the independently observable effect destination from activity input.
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(in.Marker, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	// An unavailable effect marker must fail the activity.
	if err != nil {
		return nil, err
	}
	_, err = file.WriteString("seed\n")
	return ctx.ExecutionID, errors.Join(err, file.Close())
}

// batch writes scratch data and acknowledges progress before the deliberate interruption.
func batch(ctx *workflowkit.ActivityContext, raw json.RawMessage) (any, error) {
	var in input
	// Resolve the selected interruption mode inside the activity.
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	checkpoint := 0
	// Recovery must use only the acknowledged checkpoint supplied by the controller.
	if _, err := ctx.Restore(&checkpoint); err != nil {
		return nil, err
	}
	// A replacement attempt exposes restored progress in its result.
	if ctx.Attempt > 1 {
		return checkpoint + 1, nil
	}
	// Leave temporary data behind to exercise cleanup after process loss.
	if err := os.WriteFile(ctx.WorkDir+"/scratch", []byte("temporary"), 0600); err != nil {
		return nil, err
	}
	// Interrupt only after the checkpoint's durable acknowledgement.
	if err := ctx.Checkpoint(2); err != nil {
		return nil, err
	}
	// Distinguish process death from a reported activity failure.
	switch in.Mode {
	case "crash", "unsafe", "diverge": // Simulate a lost process after the checkpoint acknowledgement.
		os.Exit(19)
	case "wait": // The test shuts down the controller while this activity owns a pod.
		time.Sleep(time.Hour)
	}
	return nil, errors.New("private fixture failure")
}
