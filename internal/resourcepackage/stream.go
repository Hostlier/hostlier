package resourcepackage

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"hostlier/internal/model"
	"hostlier/pkg/resourceprotocol"
)

func confinedBackupFile(stateDir, path string) error {
	base := filepath.Join(filepath.Clean(stateDir), ".tmp-backups")
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) || clean != path || !strings.HasPrefix(clean, base+string(os.PathSeparator)) {
		return model.Err("INVALID_BACKUP", "Backup spool path must reside in controller temporary backup directory")
	}
	info, err := os.Lstat(clean)
	if err != nil {
		return model.Err("INVALID_BACKUP", "Backup spool file unavailable")
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return model.Err("INVALID_BACKUP", "Backup spool path must be a regular file")
	}
	return nil
}

func backupToFile(ctx context.Context, m model.ResourceManager, r resourceprotocol.Request, c model.ResourceContext) (int64, error) {
	if err := confinedBackupFile(r.Backend.StateDir, r.DataFile); err != nil {
		return 0, err
	}
	streamer, ok := m.(model.StreamingBackupManager)
	if !ok {
		return 0, model.Err("UNSUPPORTED_OPERATION", "Streaming backup unavailable")
	}
	f, err := os.OpenFile(r.DataFile, os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return 0, err
	}
	n, backupErr := streamer.BackupTo(ctx, r.Name, c, f)
	if backupErr == nil {
		backupErr = f.Sync()
	}
	closeErr := f.Close()
	if backupErr != nil {
		return 0, backupErr
	}
	return n, closeErr
}

func restoreFromFile(ctx context.Context, m model.ResourceManager, r resourceprotocol.Request, c model.ResourceContext) error {
	if err := confinedBackupFile(r.Backend.StateDir, r.DataFile); err != nil {
		return err
	}
	streamer, ok := m.(model.StreamingBackupManager)
	if !ok {
		return model.Err("UNSUPPORTED_OPERATION", "Streaming restore unavailable")
	}
	f, err := os.Open(r.DataFile)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	return streamer.RestoreFrom(ctx, r.Name, f, info.Size(), c)
}
