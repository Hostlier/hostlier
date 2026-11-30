package store

import (
	"encoding/json"
	"strings"
	"testing"

	"hostlier/internal/workflowrun"
)

// TestUnifiedWorkflowCommitRollsBackOwnership checks the failure boundary between resource state and activity history.
func TestUnifiedWorkflowCommitRollsBackOwnership(t *testing.T) {
	journal, err := Open(t.TempDir(), &map[string]any{})
	// Use the real SQLite transaction that both execution drivers share.
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	run := workflowrun.Run{ID: strings.Repeat("a", 64), Kind: workflowrun.Deployment, Owner: "owner", Status: "running"}
	step := &workflowrun.Step{ID: "database", Index: 0, Recovery: workflowrun.InspectionRecovery, Status: "running"}
	// Commit a pending resource and its execution reservation together.
	if err := journal.SaveWorkflow(map[string]string{"resource": "uncertain"}, &run, step, workflowrun.Event{Kind: "activity-started"}); err != nil {
		t.Fatal(err)
	}
	step.Index = 1
	// A duplicate activity ID forces a failure after the attempted ownership update.
	if err := journal.SaveWorkflow(map[string]string{"resource": "succeeded"}, &run, step, workflowrun.Event{Kind: "activity-completed"}); err == nil {
		t.Fatal("duplicate activity accepted")
	}
	var raw []byte
	// Read the aggregate independently of the caller's mutated in-memory value.
	if err := journal.db.QueryRow("SELECT payload FROM controller_snapshot WHERE id=1").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var state map[string]string
	// Resource ownership must remain uncertain when execution completion failed to commit.
	if json.Unmarshal(raw, &state) != nil || state["resource"] != "uncertain" {
		t.Fatal("ownership committed without history", string(raw))
	}
	history, err := journal.WorkflowHistory(run.ID, 0, 50)
	// Neither the history nor caller revision may advance after rollback.
	if err != nil || len(history) != 1 || run.Revision != 1 {
		t.Fatal(history, run.Revision, err)
	}
}

// TestUnifiedWorkflowDriverIsolation prevents the application scheduler from adopting deployment effects.
func TestUnifiedWorkflowDriverIsolation(t *testing.T) {
	journal, err := Open(t.TempDir(), &map[string]any{})
	// Driver selection is tested against the indexed store, not an in-memory filter.
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	// Both kinds deliberately use the same queued lifecycle state.
	for index, kind := range []string{workflowrun.Application, workflowrun.Deployment} {
		run := workflowrun.Run{ID: strings.Repeat(string(rune('a'+index)), 64), Kind: kind, Status: "queued"}
		// Both drivers persist through the same commit function.
		if err := journal.CommitWorkflow(&run, nil, workflowrun.Event{Kind: "accepted"}); err != nil {
			t.Fatal(err)
		} // Both are persisted by the same commit function.
	}
	runs, err := journal.WorkflowRuns(workflowrun.Application, true, 100)
	// A private-pod worker must never receive a deployment run as executable app work.
	if err != nil || len(runs) != 1 || runs[0].Kind != workflowrun.Application {
		t.Fatal(runs, err)
	}
	all, err := journal.WorkflowRuns("", false, 100)
	// Shared inventory retains both types for status and history inspection.
	if err != nil || len(all) != 2 {
		t.Fatal(all, err)
	}
}

// TestWorkflowKindMigrationRetainsLegacyAppRun verifies additive upgrades preserve original history.
func TestWorkflowKindMigrationRetainsLegacyAppRun(t *testing.T) {
	root := t.TempDir()
	journal, err := Open(root, &map[string]any{})
	// First create an encrypted receipt using the existing application run format.
	if err != nil {
		t.Fatal(err)
	}
	run := workflowrun.Run{ID: strings.Repeat("c", 64), Status: "queued"}
	// Old callers omit an explicit kind.
	if err := journal.CommitWorkflow(&run, nil, workflowrun.Event{Kind: "accepted"}); err != nil {
		t.Fatal(err)
	} // Old callers omit an explicit kind.
	// Reproduce the pre-unification schema without touching its ciphertext or history.
	if _, err := journal.db.Exec("DROP INDEX workflow_run_driver; ALTER TABLE workflow_runs DROP COLUMN kind"); err != nil {
		t.Fatal(err)
	}
	journal.Close()
	reopened, err := Open(root, &map[string]any{})
	// Opening an older controller database performs the additive kind migration.
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	runs, err := reopened.WorkflowRuns(workflowrun.Application, true, 100)
	// The scheduler must still discover the same accepted application run after upgrade.
	if err != nil || len(runs) != 1 || runs[0].ID != run.ID {
		t.Fatal(runs, err)
	}
}
