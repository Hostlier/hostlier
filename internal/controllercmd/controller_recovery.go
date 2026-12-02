package controllercmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func (s *session) runControllerBackup(dir, output, config string, sqliteOnly bool) error {
	absOutput, err := filepath.Abs(output)
	if err != nil {
		return err
	}
	socket := s.flags["socket"]
	if socket == "" && dir == "/var/lib/hostlier" {
		const defaultSock = "/run/hostlier/controller.sock"
		if _, statErr := os.Stat(defaultSock); statErr == nil {
			socket = defaultSock
		}
	}
	if socket != "" {
		if err := requestLocalControllerBackup(s.ctx, socket, absOutput, config, sqliteOnly); err == nil {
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
