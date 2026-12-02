package controller

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"

	"hostlier/internal/model"
	"hostlier/internal/recovery"
)

func (c *Controller) newBackupSpoolFile(pattern string) (*os.File, string, func(), error) {
	dir := filepath.Join(c.store.Dir(), ".tmp-backups")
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
	return f, path, func() { _ = os.Remove(path) }, nil
}

// backupResourceToFile streams a native database backup directly to a private 0600 spool file
// while computing its SHA-256 digest and byte size without buffering the snapshot in RAM.
func (c *Controller) backupResourceToFile(ctx context.Context, name string, op model.ResourceContext) (string, string, int64, func(), error) {
	f, path, cleanup, err := c.newBackupSpoolFile("native-backup-*.tmp")
	if err != nil {
		return "", "", 0, nil, err
	}
	hasher := sha256.New()
	mw := io.MultiWriter(f, hasher)
	var size int64

	if streamer, ok := c.opts.ResourceManager.(model.StreamingBackupManager); ok {
		size, err = streamer.BackupTo(ctx, name, op, mw)
	} else if mgr, ok := c.opts.ResourceManager.(backupManager); ok {
		var data []byte
		data, err = mgr.Backup(ctx, name, op)
		if err == nil {
			var n int
			n, err = mw.Write(data)
			size = int64(n)
		}
	} else {
		f.Close()
		cleanup()
		return "", "", 0, nil, model.Err("UNSUPPORTED_OPERATION", "Resource backup unavailable")
	}
	if err == nil && size <= 0 {
		err = model.Err("BACKUP_SIZE", "Backup must contain data")
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		cleanup()
		return "", "", 0, nil, err
	}
	if closeErr != nil {
		cleanup()
		return "", "", 0, nil, closeErr
	}
	return path, hex.EncodeToString(hasher.Sum(nil)), size, cleanup, nil
}

// restoreResourceFromFile streams a decrypted snapshot file into the selected engine adapter.
func (c *Controller) restoreResourceFromFile(ctx context.Context, name, path string, size int64, op model.ResourceContext) error {
	if streamer, ok := c.opts.ResourceManager.(model.StreamingBackupManager); ok {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		return streamer.RestoreFrom(ctx, name, f, size, op)
	}
	if mgr, ok := c.opts.ResourceManager.(backupManager); ok {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return mgr.Restore(ctx, name, data, op)
	}
	return model.Err("UNSUPPORTED_OPERATION", "Resource restore unavailable")
}

func (c *Controller) decryptBackupToSpool(id string) (string, int64, func(), error) {
	f, path, cleanup, err := c.newBackupSpoolFile("restore-decrypt-*.tmp")
	if err != nil {
		return "", 0, nil, err
	}
	size, err := c.store.DecryptBlobToWriter(id+".backup", f)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		cleanup()
		return "", 0, nil, err
	}
	if closeErr != nil {
		cleanup()
		return "", 0, nil, closeErr
	}
	return path, size, cleanup, nil
}

func putRecoveryFile(ctx context.Context, d *recovery.Destination, key, filePath string, size int64) error {
	if streamer, ok := d.Objects.(recovery.StreamingObjects); ok {
		f, err := os.Open(filePath)
		if err != nil {
			return err
		}
		defer f.Close()
		return streamer.PutStream(ctx, key, f, size)
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return err
	}
	return d.Objects.Put(ctx, key, data)
}

func openRecoveryStream(ctx context.Context, d *recovery.Destination, key string, dst io.Writer) (recovery.BundleMeta, string, error) {
	var rc io.ReadCloser
	if streamer, ok := d.Objects.(recovery.StreamingObjects); ok {
		var err error
		rc, err = streamer.GetStream(ctx, key)
		if err != nil {
			return recovery.BundleMeta{}, "", err
		}
	} else {
		raw, err := d.Objects.Get(ctx, key)
		if err != nil {
			return recovery.BundleMeta{}, "", err
		}
		rc = io.NopCloser(bytes.NewReader(raw))
	}
	defer rc.Close()
	hasher := sha256.New()
	meta, err := recovery.OpenStream(d.Key, io.TeeReader(rc, hasher), dst)
	if err != nil {
		return recovery.BundleMeta{}, "", err
	}
	// Drain any remaining bytes (none expected) so the ciphertext digest covers the full object.
	if n, drainErr := io.Copy(io.Discard, io.TeeReader(rc, hasher)); drainErr != nil || n > 0 {
		return recovery.BundleMeta{}, "", errors.New("unexpected trailing bytes in recovery object")
	}
	return meta, hex.EncodeToString(hasher.Sum(nil)), nil
}

func fileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
