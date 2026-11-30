package controller

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hostlier/internal/store"
	"hostlier/internal/workflowrun"
)

// TestWorkflowPinsReconcileAbandonedAdmission keeps only code still needed by durable executions.
func TestWorkflowPinsReconcileAbandonedAdmission(t *testing.T) {
	root := t.TempDir()
	journal, err := store.Open(root, &map[string]any{})
	// Reconciliation must consult real durable receipts before deleting code.
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	executor := &workflowPodExecutor{root: root}
	orphan, retained := strings.Repeat("a", 64), strings.Repeat("b", 64)
	// Simulate one pre-admission crash and one resumable failed execution.
	for _, id := range []string{orphan, retained} {
		// Both pins initially have private controller-owned directories.
		if err := os.MkdirAll(executor.directory(id), 0700); err != nil {
			t.Fatal(err)
		}
	}
	run := workflowrun.Run{ID: retained, Owner: "owner", Status: "failed"}
	// Retained failure requires its original executable even after a controller restart.
	if err := journal.CommitWorkflow(&run, nil, workflowrun.Event{Kind: "failed"}); err != nil {
		t.Fatal(err)
	}
	// Startup reclaims only pins whose durable ownership has ended or never existed.
	if err := executor.reconcilePins(journal); err != nil {
		t.Fatal(err)
	}
	// The abandoned admission must no longer consume controller storage.
	if _, err := os.Stat(executor.directory(orphan)); !os.IsNotExist(err) {
		t.Fatal("orphan pin survived", err)
	}
	// The failed run must remain resumable with its exact original code.
	if _, err := os.Stat(executor.directory(retained)); err != nil {
		t.Fatal("recovery code removed", err)
	}
}

// TestWorkflowPinsRejectRedirectedRecoveryRoot prevents cleanup following an administrative symlink.
func TestWorkflowPinsRejectRedirectedRecoveryRoot(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	// Redirect the apparent pin root to data outside the controller's ownership boundary.
	if err := os.Symlink(outside, filepath.Join(root, "workflow-programs")); err != nil {
		t.Fatal(err)
	}
	executor := &workflowPodExecutor{root: root}
	// Validation must fail before reconciliation needs a journal or examines child artifacts.
	if err := executor.reconcilePins(nil); err == nil {
		t.Fatal("redirected pin cleanup accepted")
	}
}
