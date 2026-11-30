package workflowrun_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"hostlier/internal/workflowrun"
)

// TestDeploymentHistoryPlaybackSupportsExistingResultSize preserves the larger deployment protocol boundary.
func TestDeploymentHistoryPlaybackSupportsExistingResultSize(t *testing.T) {
	data, _ := json.Marshal(map[string]string{"state": strings.Repeat("x", 200<<10)})
	event := workflowrun.Event{Version: 1, RunID: strings.Repeat("a", 64), Sequence: 1, Kind: "activity-completed", Data: data}
	var history bytes.Buffer
	// Export uses the exact shared JSONL event format, not the smaller app activity wire protocol.
	if err := json.NewEncoder(&history).Encode(event); err != nil {
		t.Fatal(err)
	}
	seen := 0
	// Playback must preserve the complete result without invoking any authored workflow code.
	err := workflowrun.Playback(&history, func(item workflowrun.Event) error {
		seen++
		// Large legacy deployment receipts must not be truncated to the app checkpoint budget.
		if !bytes.Equal(item.Data, event.Data) {
			t.Fatal("deployment history changed during playback")
		}
		return nil
	})
	// A valid oversized deployment result still yields exactly one contiguous event.
	if err != nil || seen != 1 {
		t.Fatal(seen, err)
	}
}
