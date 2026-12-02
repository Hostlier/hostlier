package controllercmd

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"

	"connectrpc.com/connect"
	pb "hostlier/internal/controlrpc"
	"hostlier/internal/controlrpc/controlrpcconnect"
	"hostlier/internal/model"
	"hostlier/internal/store"
)

// controllerRecovery executes online or offline backups and offline restores.
func (s *session) controllerRecovery() error {
	dir := defaultValue(s.flags["state-dir"], "/var/lib/hostlier")
	// Require explicit local paths before reading protected controller material.
	switch s.sub {
	// Select the explicitly requested recovery operation.
	case "backup":
		// Validate the precondition before accepting protected state.
		if s.flags["output"] == "" {
			return fmt.Errorf("controller backup requires --output FILE")
		}
		if err := s.runControllerBackup(dir, s.flags["output"], s.recoveryConfig(), s.flags["sqlite-only"] == "true"); err != nil {
			return err
		}
		if s.flags["sqlite-only"] == "true" {
			_, err := fmt.Fprintln(s.out, "Controller SQLite snapshot complete without stopping the controller.")
			return err
		}
	// Select the explicitly requested recovery operation.
	case "restore":
		// Validate the precondition before accepting protected state.
		if s.flags["source-stopped"] != "true" {
			return fmt.Errorf("restore requires --source-stopped after stopping the original controller")
		}
		tarPath, _, cleanup, err := s.resolveRecoveryArchive(s.ctx, dir, false)
		if err != nil {
			return fmt.Errorf("controller restore requires --input FILE (or --from-s3 OBJECT_ID --data-config FILE --destination ID) and a new --state-dir DIR: %w", err)
		}
		if cleanup != nil {
			defer cleanup()
		}
		// Propagate failures before publishing recovery state.
		if err := store.Restore(tarPath, dir); err != nil {
			return err
		}
	// Select the explicitly requested recovery operation.
	default:
		return fmt.Errorf("unsupported controller recovery command")
	}
	_, err := fmt.Fprintln(s.out, "Controller metadata recovery complete. Keep the original controller stopped during restore; database contents and application volumes require separate backups.")
	return err
}

// runControllerBackup coordinates online socket-backed snapshots with offline/direct fallback.
func (s *session) runControllerBackup(dir, output, config string, sqliteOnly bool) error {
	absOutput, err := filepath.Abs(output)
	// Reject unresolvable destination paths before contacting the daemon or touching state.
	if err != nil {
		return err
	}
	// Fail fast when the caller-visible target path already exists or lacks a valid parent directory.
	if err := validateControllerBackupTarget(absOutput); err != nil {
		return err
	}
	socket := resolveLocalControllerSocket(s.flags["socket"], dir)
	// Stage socket-backed snapshots inside the shared state directory so systemd PrivateTmp/ProtectHome never hides output.
	if socket != "" {
		if err := runSocketControllerBackup(s.ctx, socket, dir, absOutput, config, sqliteOnly); err == nil {
			return nil
		} else if s.flags["socket"] != "" {
			return err
		}
	}
	if sqliteOnly {
		return store.SnapshotSQLite(dir, absOutput)
	}
	err = store.Export(dir, absOutput, config)
	if errors.Is(err, store.ErrStateLocked) {
		return store.ExportOnline(dir, absOutput, config)
	}
	return err
}

// resolveLocalControllerSocket selects an explicit socket or the installed daemon socket when present.
func resolveLocalControllerSocket(explicit, dir string) string {
	if explicit != "" {
		return explicit
	}
	if dir != "/var/lib/hostlier" {
		return ""
	}
	const defaultSock = "/run/hostlier/controller.sock"
	if _, err := os.Stat(defaultSock); err == nil {
		return defaultSock
	}
	return ""
}

// runSocketControllerBackup asks the running daemon to write into state-dir staging, then publishes to the caller's target.
func runSocketControllerBackup(ctx context.Context, socket, dir, absOutput, config string, sqliteOnly bool) error {
	staged, err := stageLocalBackupPath(dir)
	// Do not contact the daemon if the shared staging directory cannot be prepared safely.
	if err != nil {
		return err
	}
	defer os.Remove(staged)
	// Request the live snapshot into the host-shared staging path outside PrivateTmp/ProtectHome.
	if err := requestLocalControllerBackup(ctx, socket, staged, config, sqliteOnly); err != nil {
		return err
	}
	return publishStagedBackup(staged, absOutput)
}

// validateControllerBackupTarget rejects existing destinations and missing parent directories in the caller namespace.
func validateControllerBackupTarget(absOutput string) error {
	if _, err := os.Lstat(absOutput); !errors.Is(err, os.ErrNotExist) {
		return model.Err("INVALID_BACKUP", "Controller backup output path must not already exist")
	}
	parent, err := os.Stat(filepath.Dir(absOutput))
	if err != nil || !parent.IsDir() {
		return model.Err("INVALID_BACKUP", "Controller backup parent directory is unavailable")
	}
	return nil
}

// stageLocalBackupPath allocates an unused private staging path inside the shared controller state directory.
func stageLocalBackupPath(dir string) (string, error) {
	stageDir := filepath.Join(dir, ".tmp-backups")
	if err := os.MkdirAll(stageDir, 0700); err != nil {
		return "", err
	}
	info, err := os.Lstat(stageDir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", model.Err("INVALID_BACKUP", "Controller backup staging directory is unsafe")
	}
	if err := os.Chmod(stageDir, 0700); err != nil {
		return "", err
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return filepath.Join(stageDir, "local-"+hex.EncodeToString(raw[:])+".tmp"), nil
}

// publishStagedBackup atomically publishes a daemon-written staged snapshot into the caller's target path.
func publishStagedBackup(staged, absOutput string) error {
	info, err := os.Lstat(staged)
	// Catch mount-namespace mismatches instead of reporting success for a missing output file.
	if err != nil || !info.Mode().IsRegular() {
		return model.Err("BACKUP_FAILED", "Controller backup file was not visible in shared staging")
	}
	// Prefer an atomic hard link so an existing target can never be overwritten on the same filesystem.
	if err := os.Link(staged, absOutput); err == nil {
		return os.Remove(staged)
	} else if os.IsExist(err) {
		return model.Err("INVALID_BACKUP", "Controller backup output path must not already exist")
	}
	return copyStagedBackup(staged, absOutput)
}

// copyStagedBackup streams a staged backup across filesystems with owner-only exclusive creation.
func copyStagedBackup(staged, absOutput string) error {
	src, err := os.Open(staged)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(absOutput, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err = io.Copy(dst, src); err == nil {
		err = dst.Sync()
	}
	closeErr := dst.Close()
	if err != nil || closeErr != nil {
		_ = os.Remove(absOutput)
		if err != nil {
			return err
		}
		return closeErr
	}
	return nil
}

func requestLocalControllerBackup(ctx context.Context, socket, output, config string, sqliteOnly bool) error {
	payload, err := json.Marshal(map[string]any{
		"output":     output,
		"config":     config,
		"sqliteOnly": sqliteOnly,
	})
	if err != nil {
		return err
	}
	transport := &http.Transport{
		Protocols: new(http.Protocols),
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}
	transport.Protocols.SetUnencryptedHTTP2(true)
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	api := controlrpcconnect.NewControllerClient(client, "http://localhost", connect.WithGRPC(), connect.WithReadMaxBytes(65536+1024))
	_, err = api.Command(ctx, connect.NewRequest(&pb.CommandRequest{Method: "POST", Route: "/v1/controller/backup", JsonBody: payload}))
	if err != nil {
		var cause *connect.Error
		if errors.As(err, &cause) {
			if code := cause.Meta().Get("hostlier-error-code"); code != "" {
				return model.Err(code, cause.Message())
			}
		}
		return err
	}
	return nil
}

// recoveryConfig includes the installed configuration when no custom path was supplied.
func (s *session) recoveryConfig() string {
	// A custom server configuration must be explicitly included in its recovery bundle.
	if path := s.flags["config"]; path != "" {
		return path
	}
	const installed = "/etc/hostlier/config.yaml"
	// Development stores may have no installed server configuration.
	if _, err := os.Stat(installed); err == nil {
		return installed
	}
	return ""
}
