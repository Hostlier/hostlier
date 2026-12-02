package store

import (
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"hostlier/internal/model"
)

// ExportOnline captures a consistent controller metadata archive while the controller
// daemon continues running, using SQLite WAL mode and VACUUM INTO without stopping the engine.
func ExportOnline(dir, output, config string) error {
	return exportOnlineWithConfiguration(dir, output, config, "/etc/hostlier", "/var/lib/caddy")
}

// SnapshotSQLite creates a standalone owner-only (0600) consistent copy of state.db
// using SQLite WAL + VACUUM INTO without stopping a running controller.
func SnapshotSQLite(dir, output string) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return errors.New("backup requires the original absolute state directory")
	}
	if err := model.ValidateRecoveryLocation(dir); err != nil {
		return err
	}
	if err := safeStateDirectory(dir); err != nil {
		return err
	}
	db, err := openOnlineSnapshotDB(dir)
	if err != nil {
		return err
	}
	defer db.Close()
	return vacuumIntoOutput(db, output)
}

// SnapshotSQLite writes a standalone owner-only (0600) consistent copy of state.db
// directly from the live store connection.
func (s *Store) SnapshotSQLite(output string) error {
	if s.db == nil {
		return errors.New("controller store is closed")
	}
	return vacuumIntoOutput(s.db, output)
}

// CaptureExport captures the consistent SQLite snapshot and state-directory files
// under the caller's lock so the final tar write can run without blocking controller traffic.
func (s *Store) CaptureExport(config string) (map[string][]byte, error) {
	if s.db == nil {
		return nil, errors.New("controller store is closed")
	}
	dir := s.dir
	scratch, err := privateSnapshotDir(dir)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(scratch)
	snapshot := filepath.Join(scratch, "state.db")
	if _, err = s.db.Exec("VACUUM INTO ?", snapshot); err != nil {
		return nil, err
	}
	files, err := recoveryFiles(dir, snapshot, config)
	if err != nil {
		return nil, err
	}
	origin, _ := json.Marshal(model.RecoveryOrigin{StateDirectory: dir})
	files["recovery-origin.json"] = origin
	return files, nil
}

// FinalizeExport appends system/edge configuration and writes the checksummed archive off-lock.
func FinalizeExport(output string, files map[string][]byte, settingsRoot, caddyRoot string) error {
	if err := collectServerConfiguration(files, settingsRoot); err != nil {
		return err
	}
	if err := collectCaddyState(files, caddyRoot); err != nil {
		return err
	}
	return writeBundle(output, files)
}

func exportOnlineWithConfiguration(dir, output, config, settingsRoot, caddyRoot string) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return errors.New("backup requires the original absolute state directory")
	}
	if err := model.ValidateRecoveryLocation(dir); err != nil {
		return err
	}
	if err := safeStateDirectory(dir); err != nil {
		return err
	}
	db, err := openOnlineSnapshotDB(dir)
	if err != nil {
		return err
	}
	defer db.Close()
	scratch, err := privateSnapshotDir(dir)
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	snapshot := filepath.Join(scratch, "state.db")
	if _, err = db.Exec("VACUUM INTO ?", snapshot); err != nil {
		return err
	}
	files, err := recoveryFiles(dir, snapshot, config)
	if err != nil {
		return err
	}
	origin, _ := json.Marshal(model.RecoveryOrigin{StateDirectory: dir})
	files["recovery-origin.json"] = origin
	return FinalizeExport(output, files, settingsRoot, caddyRoot)
}

// openOnlineSnapshotDB opens state.db concurrently without acquiring controller.lock
// and authenticates secret.key against the persisted key_check before snapshotting.
func openOnlineSnapshotDB(dir string) (*sql.DB, error) {
	keyPath := filepath.Join(dir, "secret.key")
	if err := regularOrMissing(keyPath); err != nil {
		return nil, err
	}
	key, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, errors.New("invalid secret encryption key")
	}
	dbPath := filepath.Join(dir, "state.db")
	if err := regularOrMissing(dbPath); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(dbPath); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("PRAGMA busy_timeout=5000"); err != nil {
		db.Close()
		return nil, err
	}
	var check string
	var version int
	if err = db.QueryRow("SELECT key_check, schema_version FROM controller_snapshot WHERE id=1").Scan(&check, &version); err != nil {
		db.Close()
		return nil, err
	}
	if version != 1 {
		db.Close()
		return nil, errors.New("unsupported controller SQLite schema version")
	}
	if check != authenticateKeyCheck(key) {
		db.Close()
		return nil, errors.New("incorrect secret encryption key")
	}
	return db, nil
}

func authenticateKeyCheck(key []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("hostlier-secret-write-v1\x00"))
	mac.Write([]byte("controller-key-check-v1"))
	return "hmac:" + hex.EncodeToString(mac.Sum(nil))
}

func privateSnapshotDir(base string) (string, error) {
	parent := filepath.Join(filepath.Clean(base), ".tmp-backups")
	if err := os.MkdirAll(parent, 0700); err != nil {
		return "", err
	}
	_ = os.Chmod(parent, 0700)
	dir, err := os.MkdirTemp(parent, "snap-*")
	if err != nil {
		return "", err
	}
	_ = os.Chmod(dir, 0700)
	return dir, nil
}

func vacuumIntoOutput(db *sql.DB, output string) error {
	parent := filepath.Dir(filepath.Clean(output))
	scratch, err := os.MkdirTemp(parent, ".hostlier-sqlite-snap-*")
	if err != nil {
		return err
	}
	_ = os.Chmod(scratch, 0700)
	defer os.RemoveAll(scratch)
	snapshot := filepath.Join(scratch, "state.db")
	if _, err = db.Exec("VACUUM INTO ?", snapshot); err != nil {
		return err
	}
	src, err := os.Open(snapshot)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(dst, src)
	if copyErr == nil {
		copyErr = dst.Sync()
	}
	closeErr := dst.Close()
	if copyErr != nil {
		_ = os.Remove(output)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(output)
		return closeErr
	}
	return nil
}
