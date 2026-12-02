package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

// TestOnlineExportAndSQLiteSnapshotWhileWriterOpen proves SQLite WAL mode supports
// live metadata backup and standalone SQLite snapshots without stopping the controller.
func TestOnlineExportAndSQLiteSnapshotWhileWriterOpen(t *testing.T) {
	dir := t.TempDir()
	state := map[string]any{"eventSequence": float64(10)}
	writer, err := Open(dir, &state)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()

	cipher, err := writer.Encrypt("live-secret")
	if err != nil {
		t.Fatal(err)
	}
	if err = writer.Save(map[string]any{"eventSequence": float64(77), "secret": cipher}); err != nil {
		t.Fatal(err)
	}

	// 1. Live full metadata bundle export while writer still holds controller.lock.
	bundle := filepath.Join(t.TempDir(), "live.tar")
	if err = ExportOnline(dir, bundle, ""); err != nil {
		t.Fatalf("online export failed while writer open: %v", err)
	}

	// 2. Live standalone SQLite copy while writer still holds controller.lock.
	sqliteCopy := filepath.Join(t.TempDir(), "state-copy.db")
	if err = SnapshotSQLite(dir, sqliteCopy); err != nil {
		t.Fatalf("online sqlite snapshot failed while writer open: %v", err)
	}
	stat, err := os.Stat(sqliteCopy)
	if err != nil || stat.Mode().Perm() != 0600 {
		t.Fatalf("expected 0600 sqlite snapshot, got err=%v mode=%v", err, stat)
	}
	db, err := sql.Open("sqlite", sqliteCopy)
	if err != nil {
		t.Fatal(err)
	}
	var payload []byte
	if err = db.QueryRow("SELECT payload FROM controller_snapshot WHERE id=1").Scan(&payload); err != nil || len(payload) == 0 {
		db.Close()
		t.Fatalf("copied sqlite unreadable: %v", err)
	}
	db.Close()

	// 3. The live writer continues committing normally after online backups.
	if err = writer.Save(map[string]any{"eventSequence": float64(78), "secret": cipher}); err != nil {
		t.Fatalf("live writer failed after online backup: %v", err)
	}

	// 4. Restoring the online bundle recovers the exact committed state and secret.
	dest := filepath.Join(t.TempDir(), "restored")
	if err = Restore(bundle, dest); err != nil {
		t.Fatalf("restore of online bundle failed: %v", err)
	}
	recovered := map[string]any{}
	restoredStore, err := Open(dest, &recovered)
	if err != nil {
		t.Fatal(err)
	}
	defer restoredStore.Close()
	if recovered["eventSequence"] != float64(77) {
		t.Fatalf("unexpected recovered sequence: %+v", recovered)
	}
	plain, err := restoredStore.Decrypt(recovered["secret"].(string))
	if err != nil || plain != "live-secret" {
		t.Fatalf("failed to decrypt restored secret: plain=%q err=%v", plain, err)
	}
}
