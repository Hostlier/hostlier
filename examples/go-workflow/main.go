// Command go-workflow demonstrates checkpointed work in one Hostlier private pod.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"hostlier/pkg/workflowkit"
)

// input supplies a small batch and an optional first-attempt failure for recovery practice.
type input struct {
	Values   []int64 `json:"values"`
	FailOnce bool    `json:"failOnce,omitempty"`
}

// progress is self-contained because the previous pod's scratch directory is discarded.
type progress struct {
	Next  int   `json:"next"`
	Total int64 `json:"total"`
}

// main serves the complete workflow through controller-owned standard input and output.
func main() {
	err := serve()
	// Standard output belongs to the protocol; diagnostics must use standard error.
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// serve builds the common activity and workflow contracts before accepting an execution.
func serve() error {
	activity, err := workflowkit.BuildActivity(workflowkit.Activity{ResumeSafe: true, Run: sum})
	// Validate the activity contract before copying it into the workflow registry.
	if err != nil {
		return err
	}
	program, err := workflowkit.BuildWorkflow(workflowkit.Definition{
		Name: "batch-total", Version: "v1", Run: orchestrate,
		Activities: map[string]workflowkit.Activity{"sum": activity},
	})
	// Invalid declarations must fail before any workflow is served.
	if err != nil {
		return err
	}
	return program.Serve(context.Background(), os.Stdin, os.Stdout)
}

// orchestrate uses only recorded activity results, making the control flow deterministic.
func orchestrate(ctx *workflowkit.Context, raw json.RawMessage) (any, error) {
	return workflowkit.Execute[json.RawMessage, progress](ctx, "batch", "sum", raw)
}

// sum resumes pure computation from the latest acknowledged progress.
func sum(ctx *workflowkit.ActivityContext, raw json.RawMessage) (any, error) {
	in, err := parseInput(raw)
	// Validate the entire batch before recording any computation progress.
	if err != nil {
		return nil, err
	}
	state := progress{}
	// A replacement pod receives the previous acknowledged state, not the previous Go stack.
	if _, err := ctx.Restore(&state); err != nil {
		return nil, err
	}
	// Only work after the checkpoint needs to be computed again.
	for state.Next < len(in.Values) {
		value := in.Values[state.Next]
		state.Total += value
		state.Next++
		// Do not advance to the next item until progress is durable outside the pod.
		if err := ctx.Checkpoint(state); err != nil {
			return nil, err
		}
		// An explicit failure demonstrates manual resume without losing the first item.
		if in.FailOnce && ctx.Attempt == 1 && state.Next == 1 {
			return nil, errors.New("demonstration failure; resume this run")
		}
	}
	return state, nil
}

// parseInput keeps the example's numeric and checkpoint budgets deliberately small.
func parseInput(raw json.RawMessage) (input, error) {
	var in input
	// Input validation is part of the recorded activity outcome.
	if err := json.Unmarshal(raw, &in); err != nil {
		return in, err
	}
	// Each item records a checkpoint, so bound the size of the demonstration history.
	if len(in.Values) > 1000 {
		return in, errors.New("at most 1000 values are supported")
	}
	// Check every value before accepting the activity's first progress update.
	for _, value := range in.Values {
		// This bound prevents integer overflow even for the maximum accepted batch.
		if value < -1000000 || value > 1000000 {
			return in, errors.New("values must be between -1000000 and 1000000")
		}
	}
	return in, nil
}
