package controller

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"hostlier/internal/model"
	"hostlier/internal/store"
)

type localBackupRequest struct {
	Output     string `json:"output"`
	Config     string `json:"config,omitempty"`
	SQLiteOnly bool   `json:"sqliteOnly,omitempty"`
}

func validateLocalBackupOutput(output string) error {
	if output == "" || !filepath.IsAbs(output) || filepath.Clean(output) != output {
		return model.Err("INVALID_BACKUP", "Controller backup requires a clean absolute output path")
	}
	if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
		return model.Err("INVALID_BACKUP", "Controller backup output path must not already exist")
	}
	parent := filepath.Dir(output)
	info, err := os.Lstat(parent)
	if err != nil {
		return model.Err("INVALID_BACKUP", "Controller backup parent directory is unavailable")
	}
	// Resolve standard OS aliases (macOS /tmp -> /private/tmp, /var -> /private/var) while rejecting arbitrary leaf symlinks.
	if info.Mode()&os.ModeSymlink != 0 {
		resolved, resErr := filepath.EvalSymlinks(parent)
		if resErr != nil || (parent != "/tmp" && parent != "/var") {
			return model.Err("INVALID_BACKUP", "Controller backup parent directory must not be a symlink")
		}
		info, err = os.Lstat(resolved)
		if err != nil || !info.IsDir() {
			return model.Err("INVALID_BACKUP", "Controller backup parent directory is unavailable")
		}
	} else if !info.IsDir() {
		return model.Err("INVALID_BACKUP", "Controller backup parent path is not a directory")
	}
	return nil
}

// localControllerBackup performs a live, zero-downtime SQLite WAL backup on the running
// controller without stopping hostlier.service. Reachable only over the root-owned local Unix socket.
func (c *Controller) localControllerBackup(r *http.Request) (any, error) {
	var body localBackupRequest
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	if err := validateLocalBackupOutput(body.Output); err != nil {
		return nil, err
	}
	if body.Config != "" {
		if !filepath.IsAbs(body.Config) || filepath.Clean(body.Config) != body.Config {
			return nil, model.Err("INVALID_BACKUP", "Controller backup config path must be a clean absolute path")
		}
		if fi, err := os.Lstat(body.Config); err != nil || !fi.Mode().IsRegular() || fi.Mode()&os.ModeSymlink != 0 {
			return nil, model.Err("INVALID_BACKUP", "Controller backup config file must be a regular file")
		}
	}
	if body.SQLiteOnly {
		if err := c.store.SnapshotSQLite(body.Output); err != nil {
			c.log("Online SQLite controller backup failed", "", "error")
			return nil, model.Err("BACKUP_FAILED", "Controller SQLite backup failed; verify output path and inspect controller diagnostics")
		}
		return map[string]any{"output": body.Output, "sqliteOnly": true, "online": true}, nil
	}
	files, err := c.store.CaptureExport(body.Config)
	if err != nil {
		c.log("Online controller backup capture failed", "", "error")
		return nil, model.Err("BACKUP_FAILED", "Controller backup capture failed; inspect controller diagnostics")
	}
	// Release the controller state lock before collecting system/edge files and writing the archive.
	c.mu.Unlock()
	finalizeErr := store.FinalizeExport(body.Output, files, "/etc/hostlier", "/var/lib/caddy")
	c.mu.Lock()
	if finalizeErr != nil {
		c.log("Online controller backup finalization failed", "", "error")
		return nil, model.Err("BACKUP_FAILED", "Controller backup failed; verify output path and inspect controller diagnostics")
	}
	return map[string]any{"output": body.Output, "sqliteOnly": false, "online": true}, nil
}
