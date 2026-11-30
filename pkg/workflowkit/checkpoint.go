package workflowkit

import (
	"context"
	"encoding/json"
	"errors"
)

// ActivityContext provides a stable effect identity and the last acknowledged checkpoint.
// WorkDir is temporary and is removed after this attempt; checkpoints must be self-contained.
type ActivityContext struct {
	context.Context
	RunID, ExecutionID, WorkDir string
	Attempt                     int
	checkpoint                  json.RawMessage
	workflow                    *Context
	id                          string
}

// Restore decodes the last checkpoint, or reports false when none was acknowledged.
func (c *ActivityContext) Restore(destination any) (bool, error) {
	// A new activity must distinguish absence from a zero-valued saved checkpoint.
	if len(c.checkpoint) == 0 {
		return false, nil
	}
	err := json.Unmarshal(c.checkpoint, destination)
	return err == nil, err
}

// Checkpoint waits for durable controller acknowledgement before returning success.
// It does not make external effects atomic; use ExecutionID and checkpoint-aware idempotency.
func (c *ActivityContext) Checkpoint(value any) error {
	data, err := json.Marshal(value)
	// Invalid state must not replace a previously acknowledged checkpoint.
	if err != nil {
		return err
	}
	reply, err := c.workflow.exchange(Message{Kind: "checkpoint", ID: c.id, Data: data})
	// Only a positive commit acknowledgement changes the activity's local checkpoint.
	if err == nil && reply.Action != "saved" {
		err = errors.New("checkpoint was not acknowledged")
		c.workflow.failure = err
	}
	// Persist-before-ack allows the next attempt to recover even if this reply was lost.
	if err == nil {
		c.checkpoint = data
	}
	return err
}
