package controllercmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"hostlier/internal/controller"
	"hostlier/internal/model"
	"hostlier/internal/store"
)

// TestControllerRecoveryCLI exercises offline backup and restore through the packaged command dispatcher.
func TestControllerRecoveryCLI(t *testing.T) {
	source := t.TempDir()
	state := map[string]any{"eventSequence": float64(63)}
	writer, err := store.Open(source, &state)
	// The fixture must commit initial controller state before invoking the CLI.
	if err != nil {
		t.Fatal(err)
	}
	// Persist an event sequence representative of a controller with prior operations.
	if err = writer.Save(map[string]any{"eventSequence": float64(63)}); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	config := filepath.Join(t.TempDir(), "config.yaml")
	os.WriteFile(config, []byte("version: 1\n"), 0600)
	bundle := filepath.Join(t.TempDir(), "backup.tar")
	output := &bytes.Buffer{}
	// Backup runs without any remote controller or authentication profile.
	if err = Run(context.Background(), []string{"controller", "backup", "--state-dir", source, "--output", bundle, "--config", config}, bytes.NewReader(nil), output, output); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "restored")
	// Restore requires the explicit assertion that the original controller is stopped.
	if err = Run(context.Background(), []string{"controller", "restore", "--state-dir", destination, "--input", bundle, "--source-stopped"}, bytes.NewReader(nil), output, output); err != nil {
		t.Fatal(err)
	}
	recovered := map[string]any{}
	writer, err = store.Open(destination, &recovered)
	// The recovered SQLite store must be independently reopenable.
	if err != nil {
		t.Fatal(err)
	}
	writer.Close()
	// Preserve event cursors across the command-level recovery flow.
	if recovered["eventSequence"] != float64(63) {
		t.Fatal(recovered)
	}
}

// TestControllerOnlineBackupWhileRunning exercises live backup and --sqlite-only without stopping the store.
func TestControllerOnlineBackupWhileRunning(t *testing.T) {
	source := t.TempDir()
	state := map[string]any{"eventSequence": float64(88)}
	writer, err := store.Open(source, &state)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err = writer.Save(map[string]any{"eventSequence": float64(88)}); err != nil {
		t.Fatal(err)
	}

	bundle := filepath.Join(t.TempDir(), "online-backup.tar")
	output := &bytes.Buffer{}
	if err = Run(context.Background(), []string{"controller", "backup", "--state-dir", source, "--output", bundle}, bytes.NewReader(nil), output, output); err != nil {
		t.Fatalf("online CLI backup failed while store open: %v", err)
	}

	sqliteCopy := filepath.Join(t.TempDir(), "online.db")
	if err = Run(context.Background(), []string{"controller", "backup", "--state-dir", source, "--output", sqliteCopy, "--sqlite-only"}, bytes.NewReader(nil), output, output); err != nil {
		t.Fatalf("online --sqlite-only backup failed while store open: %v", err)
	}
	if _, err := os.Stat(sqliteCopy); err != nil {
		t.Fatal(err)
	}

	destination := filepath.Join(t.TempDir(), "restored-online")
	if err = Run(context.Background(), []string{"controller", "restore", "--state-dir", destination, "--input", bundle, "--source-stopped"}, bytes.NewReader(nil), output, output); err != nil {
		t.Fatal(err)
	}
	recovered := map[string]any{}
	r, err := store.Open(destination, &recovered)
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	if recovered["eventSequence"] != float64(88) {
		t.Fatalf("expected 88, got %+v", recovered)
	}
}

// TestControllerSocketBackupStagesInSharedStateDir verifies socket-backed backups land at the caller's target.
func TestControllerSocketBackupStagesInSharedStateDir(t *testing.T) {
	dir := t.TempDir()
	sockDir, err := os.MkdirTemp("/tmp", "hl-sock-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "c.sock")
	srv, err := controller.NewControlPlane(controller.Options{
		StateDir: dir,
		Config:   model.ServerConfig{Version: 1, Domains: []string{"example.com"}},
		Hostname: "ctrl.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Listen(controller.ListenOptions{SocketPath: sock}); err != nil {
		t.Fatal(err)
	}
	defer srv.Close(context.Background())

	outDir := t.TempDir()
	bundle := filepath.Join(outDir, "socket-backup.tar")
	sqliteCopy := filepath.Join(outDir, "socket-sqlite.db")
	output := &bytes.Buffer{}

	// Full bundle and --sqlite-only must stage under dir/.tmp-backups and publish cleanly to outDir.
	for _, args := range [][]string{
		{"controller", "backup", "--state-dir", dir, "--socket", sock, "--output", bundle},
		{"controller", "backup", "--state-dir", dir, "--socket", sock, "--output", sqliteCopy, "--sqlite-only"},
	} {
		// Each socket-backed invocation must succeed and leave no temporary staging artifact behind.
		if err := Run(context.Background(), args, bytes.NewReader(nil), output, output); err != nil {
			t.Fatalf("socket backup %v failed: %v", args, err)
		}
	}
	assertSocketBackupFiles(t, dir, bundle, sqliteCopy)
	// Existing destination must fail closed without overwriting.
	if err := Run(context.Background(), []string{"controller", "backup", "--state-dir", dir, "--socket", sock, "--output", bundle}, bytes.NewReader(nil), output, output); err == nil {
		t.Fatal("expected existing destination to be rejected")
	}
	// Missing staged file (e.g. mount-namespace mismatch) must fail explicitly instead of succeeding silently.
	if err := publishStagedBackup(filepath.Join(dir, ".tmp-backups", "missing.tmp"), filepath.Join(outDir, "never.tar")); err == nil {
		t.Fatal("expected missing staged backup to fail closed")
	}
}

// assertSocketBackupFiles verifies published backup files exist with mode 0600 and staging is empty.
func assertSocketBackupFiles(t *testing.T, dir string, paths ...string) {
	t.Helper()
	// Every published backup must exist in the caller's target directory with owner-only permissions.
	for _, path := range paths {
		info, err := os.Stat(path)
		// Reject missing, empty or overly permissive output files.
		if err != nil || info.Size() == 0 || info.Mode().Perm() != 0600 {
			t.Fatalf("unexpected published backup %s: err=%v info=%v", path, err, info)
		}
	}
	// Staging directory must not accumulate leftover temporary snapshot files.
	if leftover, err := os.ReadDir(filepath.Join(dir, ".tmp-backups")); err != nil || len(leftover) != 0 {
		t.Fatalf("expected empty .tmp-backups, got err=%v entries=%d", err, len(leftover))
	}
}
