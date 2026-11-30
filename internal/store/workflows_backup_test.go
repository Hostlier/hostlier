package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hostlier/internal/workflowrun"
)

// TestWorkflowBackupRetainsHistoryAndPins verifies the existing controller recovery boundary.
func TestWorkflowBackupRetainsHistoryAndPins(t *testing.T) {
	root := t.TempDir()
	journal, err := Open(root, &map[string]any{})
	// Backup must snapshot the real protected SQLite journal.
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	run := workflowrun.Run{ID: strings.Repeat("a", 64), Owner: "owner", Status: "failed"}
	// Retain private checkpoint history before collecting the controller bundle.
	if err := journal.CommitWorkflow(&run, nil, workflowrun.Event{Kind: "checkpoint", Data: json.RawMessage(`{"next":2}`)}); err != nil {
		t.Fatal(err)
	}
	pin := "workflow-programs/" + run.ID + "/program"
	image := ".workflow-image-" + run.ID + "/image.tar"
	// Recovery pins are durable; containerd import archives are disposable staging.
	for _, name := range []string{pin, image} {
		writeWorkflowBackupFixture(t, filepath.Join(root, name))
	}
	output := filepath.Join(t.TempDir(), "controller.tar")
	// The ordinary export must include custom journal tables without a separate workflow backup.
	if err := journal.Export(output, "", t.TempDir(), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	files, err := readBundle(output)
	// Manifest verification covers pinned code as well as the encrypted database.
	if err != nil {
		t.Fatal(err)
	}
	assertWorkflowBackup(t, files, pin, image, run.ID)
}

// writeWorkflowBackupFixture creates safe regular recovery files with private ancestry.
func writeWorkflowBackupFixture(t *testing.T, path string) {
	t.Helper()
	// Private parents must remain private when reconstructed by the backup implementation.
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	// Content identifies an immutable code pin without executing a fixture binary.
	if err := os.WriteFile(path, []byte("pinned-code"), 0600); err != nil {
		t.Fatal(err)
	}
}

// assertWorkflowBackup reopens exported SQLite bytes with the original encryption key.
func assertWorkflowBackup(t *testing.T, files map[string][]byte, pin, image, id string) {
	t.Helper()
	// Recovery keeps original code while excluding temporary imported image archives.
	if string(files[pin]) != "pinned-code" || len(files[image]) != 0 {
		t.Fatal("invalid workflow artifact backup")
	}
	root := t.TempDir()
	// Restore only the key and database needed to inspect the durable journal.
	for _, name := range []string{"state.db", "secret.key"} {
		// Preserve the private file modes used by the normal restore path.
		if err := os.WriteFile(filepath.Join(root, name), files[name], 0600); err != nil {
			t.Fatal(err)
		}
	}
	restored, err := Open(root, &map[string]any{})
	// The exported database must remain readable independently of the original store handle.
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	history, err := restored.WorkflowHistory(id, 0, 50)
	// Checkpoint events must survive export with their original application data intact.
	if err != nil || len(history) != 1 || string(history[0].Data) != `{"next":2}` {
		t.Fatal("workflow history lost in backup", err)
	}
}
