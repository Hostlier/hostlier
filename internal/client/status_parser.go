package client

import (
	"encoding/json"
	"strings"

	"hostlier/internal/model"
)

// consumeStatusFrame validates replacement identity before making it visible to a UI cache.
func consumeStatusFrame(frame operationFrame, consume func(StatusEvent) error) error {
	// Heartbeats contain no data and never replace cached state.
	if len(frame.data) == 0 {
		return nil
	}
	if frame.size = len(strings.Join(frame.data, "\n")); frame.size > MaxOperationFrameBytes {
		return model.Err("EVENT_LIMIT", "Status snapshot exceeds response limit")
	}
	var snapshot model.StatusSnapshot
	// Snapshot identity and bounded inventory are required even on an authenticated connection.
	if frame.event != "snapshot" || json.Unmarshal([]byte(strings.Join(frame.data, "\n")), &snapshot) != nil || snapshot.ID == "" || len(snapshot.Applications) > 128 || len(snapshot.Operations) > 128 {
		return model.Err("EVENT_PROTOCOL", "Invalid status snapshot")
	}
	// Local delivery is acknowledged only when the consumer accepts the complete snapshot.
	if err := consume(StatusEvent{Connected: true, Snapshot: &snapshot}); err != nil {
		return &eventConsumerFailure{cause: err}
	}
	return nil
}
