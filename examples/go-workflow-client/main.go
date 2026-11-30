// Command go-workflow-client starts an installed workflow or reconnects through an approved request.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"hostlier/pkg/workflowkit"
)

// batchInput is ordinary JSON data; the caller's Go context is supplied separately.
type batchInput struct {
	Values []int64 `json:"values"`
}

// batchResult matches the durable result returned by examples/go-workflow.
type batchResult struct {
	Next  int   `json:"next"`
	Total int64 `json:"total"`
}

// main bounds submission and observation without imposing a lifetime on an accepted run.
func main() {
	credential := flag.String("credential", "", "Private file from hostlier sdk credential export")
	requestID := flag.String("request-id", "", "Stable caller identity for this batch")
	approval := flag.String("approval", "", "Execute a previously owner-approved request")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	// A timeout stops waiting; the controller keeps executing the accepted workflow.
	if err := execute(ctx, *credential, *requestID, *approval); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// execute retains resumable approval and run identities across the caller's lifetime.
func execute(ctx context.Context, credential, requestID, approval string) error {
	client, err := workflowkit.OpenClient(credential)
	// Loading a credential never starts work or contacts the controller.
	if err != nil {
		return err
	}
	var result batchResult
	var run workflowkit.Run
	// An approval contains the original immutable input and needs no resubmission.
	if approval != "" {
		result, run, err = finishApproval(ctx, client, approval)
	} else {
		result, run, err = workflowkit.RunAndWait[batchInput, batchResult](ctx, client, "batch-total", batchInput{Values: []int64{10, 20, 30}}, workflowkit.RunOptions{RequestID: requestID})
	}
	// Print the identity even if a later wait times out so the caller can reconnect.
	if run.ID != "" {
		fmt.Fprintln(os.Stderr, "Workflow run:", run.ID)
	}
	var pending *workflowkit.ApprovalRequired
	// Existing Hostlier owner review is independent of the program submitting work.
	if errors.As(err, &pending) {
		return fmt.Errorf("review approval %s in Hostlier, then rerun with -approval %s", pending.ID, pending.ID)
	}
	// Only successful durable completion can supply a typed result.
	if err != nil {
		return err
	}
	fmt.Printf("Processed %d values; total %d\n", result.Next, result.Total)
	return nil
}

// finishApproval executes retained approved input and observes its durable result with the same Go context.
func finishApproval(ctx context.Context, client *workflowkit.Client, approval string) (batchResult, workflowkit.Run, error) {
	var result batchResult
	var run workflowkit.Run
	// The SDK cannot grant approval or substitute different workflow inputs here.
	if err := client.ExecuteApproval(ctx, approval, &run); err != nil {
		return result, run, err
	}
	run, err := client.Wait(ctx, run.ID)
	// Preserve the run receipt when observation fails or the caller stops waiting.
	if err != nil {
		return result, run, err
	}
	err = client.Result(ctx, run.ID, &result)
	return result, run, err
}
