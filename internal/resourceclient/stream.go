package resourceclient

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"

	"hostlier/internal/model"
	"hostlier/pkg/resourceprotocol"
)

func (m *Manager) backupSpoolFile(pattern string) (*os.File, string, func(), error) {
	dir := filepath.Join(m.options.StateDir, ".tmp-backups")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, "", nil, err
	}
	_ = os.Chmod(dir, 0700)
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, "", nil, err
	}
	path := f.Name()
	if err = os.Chmod(path, 0600); err != nil {
		f.Close()
		_ = os.Remove(path)
		return nil, "", nil, err
	}
	cleanup := func() { _ = os.Remove(path) }
	return f, path, cleanup, nil
}

// isLegacyDataFileRejection reports when an older resource package process exited with RESOURCE_PACKAGE
// (for example, because its strict JSON decoder rejected the newer "dataFile" request field).
func isLegacyDataFileRejection(err error) bool {
	var typed *model.Error
	return errors.As(err, &typed) && typed.Code == "RESOURCE_PACKAGE"
}

// BackupTo streams an unbounded native engine backup via a private spool file in StateDir/.tmp-backups.
// If an older installed resource package rejects the streaming dataFile field, it falls back cleanly
// to the legacy inline backup protocol (bounded to 64 MiB).
func (m *Manager) BackupTo(ctx context.Context, name string, c model.ResourceContext, dst io.Writer) (int64, error) {
	f, path, cleanup, err := m.backupSpoolFile("backup-*.tmp")
	if err != nil {
		return 0, err
	}
	defer cleanup()
	f.Close()

	req := request("backup", name, model.ResourceSpec{}, c)
	req.DataFile = path
	v, err := m.namedApproved(ctx, name, req, c.PackageDigest)
	emit(c, v.Events)
	if err != nil {
		if isLegacyDataFileRejection(err) {
			if info, statErr := os.Stat(path); statErr == nil && info.Size() == 0 {
				data, legacyErr := m.Backup(ctx, name, c)
				if legacyErr != nil {
					return 0, legacyErr
				}
				n, writeErr := dst.Write(data)
				return int64(n), writeErr
			}
		}
		return 0, err
	}
	// Backwards-compatible fallback if an older package binary ignored DataFile and returned inline Data.
	if len(v.Data) > 0 && v.DataSize == 0 {
		n, writeErr := dst.Write(v.Data)
		return int64(n), writeErr
	}
	src, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer src.Close()
	return io.Copy(dst, src)
}

// RestoreFrom streams an unbounded native engine snapshot into the package via a private spool file.
// If an older installed resource package rejects the streaming dataFile field, backups up to 64 MiB
// fall back to legacy inline Restore; larger backups return an actionable upgrade error.
func (m *Manager) RestoreFrom(ctx context.Context, name string, src io.Reader, size int64, c model.ResourceContext) error {
	if c.PackageDigest == "" {
		return model.Err("RESOURCE_PACKAGE_PREFLIGHT", "Resource restore requires a fresh package plan")
	}
	f, path, cleanup, err := m.backupSpoolFile("restore-*.tmp")
	if err != nil {
		return err
	}
	defer cleanup()
	written, err := io.Copy(f, src)
	if err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}

	engine, err := m.engine(name)
	if err != nil {
		return err
	}
	req := request("restore", name, model.ResourceSpec{}, c)
	req.DataFile = path
	v, _, err := m.call(ctx, engine, c.PackageDigest, req)
	emit(c, v.Events)
	if err != nil && isLegacyDataFileRejection(err) {
		if written > resourceprotocol.MaxBackupBytes {
			return model.Err("BACKUP_LIMIT", "Installed resource package predates streaming restore (>64 MiB); upgrade the package with hostlier package install")
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		return m.Restore(ctx, name, data, c)
	}
	return err
}
