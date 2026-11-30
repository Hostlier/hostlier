package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"hostlier/internal/workflowrun"
)

// TestWorkflowJournalCheckpointIsAtomicAndFenced checks real SQLite rollback and private storage.
func TestWorkflowJournalCheckpointIsAtomicAndFenced(t *testing.T) {
	journal, err := Open(t.TempDir(), &map[string]any{})
	// Use a real database transaction boundary for revision fencing.
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	run := workflowrun.Run{ID: strings.Repeat("a", 64), Owner: "owner", Status: "running", CreatedAt: 1, UpdatedAt: 1}
	step := &workflowrun.Step{ID: "batch", Index: 0, Status: "running", Checkpoint: json.RawMessage(`{"offset":1}`)}
	// Persist the first checkpoint before retaining a stale writer revision.
	if err := journal.CommitWorkflow(&run, step, workflowrun.Event{Kind: "checkpoint", Data: step.Checkpoint}); err != nil {
		t.Fatal(err)
	}
	stale := run
	step.Checkpoint = json.RawMessage(`{"offset":2}`)
	// Advance the authoritative checkpoint with a newer successful transaction.
	if err := journal.CommitWorkflow(&run, step, workflowrun.Event{Kind: "checkpoint", Data: step.Checkpoint}); err != nil {
		t.Fatal(err)
	}
	step.Checkpoint = json.RawMessage(`{"offset":999}`)
	// A stale writer must lose its compare-and-swap revision fence.
	if err := journal.CommitWorkflow(&stale, step, workflowrun.Event{Kind: "checkpoint", Data: step.Checkpoint}); !errors.Is(err, workflowrun.ErrConflict) {
		t.Fatal("stale checkpoint accepted", err)
	}
	retained, err := journal.WorkflowStep(run.ID, 0)
	// Transaction rollback must preserve the last acknowledged checkpoint.
	if err != nil || string(retained.Checkpoint) != `{"offset":2}` {
		t.Fatal("failed write changed checkpoint", retained, err)
	}
	history, err := journal.WorkflowHistory(run.ID, 0, 50)
	// A rejected checkpoint must not append a history event.
	if err != nil || len(history) != 2 || history[1].Sequence != 2 {
		t.Fatal("failed write changed history", history, err)
	}
}

// TestWorkflowJournalRejectsDuplicateActivityIDs prevents a changed replay position adopting an old effect.
func TestWorkflowJournalRejectsDuplicateActivityIDs(t *testing.T) {
	journal, err := Open(t.TempDir(), &map[string]any{})
	// Use the database's unique activity identity constraint for this test.
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	run := workflowrun.Run{ID: strings.Repeat("b", 64), Owner: "owner", Status: "running", CreatedAt: 1}
	step := &workflowrun.Step{ID: "once", Index: 0}
	// Persist the original activity position before testing identity reuse.
	if err := journal.CommitWorkflow(&run, step, workflowrun.Event{Kind: "started"}); err != nil {
		t.Fatal(err)
	}
	step.Index = 1
	// A new replay position cannot reuse another activity's logical ID.
	if err := journal.CommitWorkflow(&run, step, workflowrun.Event{Kind: "started"}); err == nil {
		t.Fatal("duplicate logical activity accepted")
	}
	current, err := journal.GetWorkflowRun(run.ID)
	// Constraint failure must also roll back the run revision.
	if err != nil || current.Revision != 1 {
		t.Fatal("duplicate activity advanced run", current, err)
	}
}
