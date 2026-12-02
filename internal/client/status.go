package client

import (
	"context"
	"time"

	"hostlier/internal/model"
)

// StatusEvent separates transport availability from the timestamp of the last completed capture.
type StatusEvent struct {
	Reset     bool                  `json:"reset,omitempty"`
	Connected bool                  `json:"connected"`
	Snapshot  *model.StatusSnapshot `json:"snapshot,omitempty"`
}

// WatchStatus subscribes over the WatchStatus RPC and reconnects to full replacement observations.
func (c *Client) WatchStatus(ctx context.Context, consume func(StatusEvent) error) error {
	// A nil consumer cannot acknowledge observations safely.
	if consume == nil {
		return model.Err("EVENT_PROTOCOL", "Status consumer required")
	}
	delay := 100 * time.Millisecond
	// No cursor is required because every connection starts with a full replacement.
	for {
		err := c.connectStatusRPC(ctx, consume)
		// Consumer failures and permanent authentication/protocol failures must never be retried.
		if failure := streamObservationError(err); failure != nil {
			return failure
		}
		// Connection loss is visible even when an older cached snapshot remains useful.
		if err = consume(StatusEvent{Connected: false}); err != nil {
			return err
		}
		// Cancellation interrupts reconnect delay without canceling any controller operation.
		if err = streamBackoff(ctx, delay); err != nil {
			return err
		}
		delay = min(delay*2, 2*time.Second)
	}
}
