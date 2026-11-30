package model

import (
	"context"
	"io"
)

// WorkflowExecution supplies immutable local code and bounded ephemeral pod resources.
// ProgramPath is selected by the controller, never accepted from an API request.
type WorkflowExecution struct {
	ID, ProgramPath, Digest string
	CPU, Memory             string
	Attempt, TimeoutSeconds int
}

// WorkflowRuntime executes a complete workflow in one private pod per attempt.
// Cleanup must confirm pod termination before a replacement attempt is admitted.
type WorkflowRuntime interface {
	ExecuteWorkflow(context.Context, WorkflowExecution, io.Reader, io.Writer) error
	CleanupWorkflow(context.Context, WorkflowExecution) error
}
