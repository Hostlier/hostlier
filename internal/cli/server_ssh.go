package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"hostlier/internal/client"
	"hostlier/internal/model"
)

// SSHExitError preserves the native SSH or remote command status for shell scripts.
type SSHExitError struct{ Code int }

// Error reports status without echoing potentially sensitive remote command arguments.
func (e *SSHExitError) Error() string { return fmt.Sprintf("SSH exited with status %d", e.Code) }

// ExitCode is consumed by the executable's process boundary.
func (e *SSHExitError) ExitCode() int { return e.Code }

// serverSSH streams commands through the same OpenSSH transport used during setup.
func (s *session) serverSSH() error {
	// SSH settings are local; unrelated workload options must never be silently ignored.
	if err := s.validateServerSSH(); err != nil {
		return err
	}
	profile, box, connection, err := s.savedSSHConnection()
	// Resolve the exact selected destination before any connection or provisioning.
	if err != nil {
		return err
	}
	// Revocation uses the controller approval path, never remote sudo.
	if s.flags["sudo-revoke"] != "" || (s.target == "revoke" && s.flags["sudo"] != "") {
		return s.revokeShellSudo(profile, box, connection)
	}
	if s.target == "revoke" {
		return s.revokeShell(profile, box, connection)
	}
	connection = s.overrideShellConnection(connection)
	if s.target == "configure" {
		return s.configureShell(profile, box, connection)
	}
	wantSudo := s.flags["sudo"] != "" || s.flags["root"] != ""
	sudoDuration, err := s.requestedSSHSudoDuration(wantSudo)
	if err != nil {
		return err
	}
	if wantSudo && connection.Destination != "" && !connection.Managed {
		return model.Err("SSH_NOT_MANAGED", "--sudo and --root apply to Hostlier-managed SSH accounts; use your SSH user's sudo directly or --ssh root@HOST")
	}
	// A missing setup connection or expired sudo elevation is provisioned through the saved owner login.
	if s.target == "enable" || connection.Destination == "" || (wantSudo && s.needsSudoGrant(connection)) {
		connection, err = s.enrollShell(profile, box, wantSudo, sudoDuration)
		if err != nil {
			return err
		}
		if s.target == "enable" {
			return s.print(connection)
		}
	}
	if err := validateSSHConnection(connection); err != nil {
		return err
	}
	args := s.shellSSHArguments(connection)
	command := exec.CommandContext(s.ctx, "ssh", args...)
	command.Stdin, command.Stdout, command.Stderr = s.in, s.out, s.errOut
	return sshProcessResult(s.ctx, command.Run())
}

// validateServerSSH keeps command arguments behind an explicit option boundary.
func (s *session) validateServerSSH() error {
	for flag := range s.flags {
		switch flag {
		case "server", "ssh", "ssh-config", "tty", "sudo", "root", "sudo-revoke", "for", "json", "toon":
		default:
			return model.Err("ARGUMENTS", "Unsupported SSH option --"+flag)
		}
	}
	if len(s.parsed.args) > 3 {
		return model.Err("ARGUMENTS", "Use server ssh [--server PROFILE] [--root|--sudo [--for 1h]] [-- COMMAND ARG...] or server ssh configure --ssh USER@HOST")
	}
	wantSudo := s.flags["sudo"] != "" || s.flags["root"] != ""
	if s.flags["for"] != "" && !wantSudo {
		return model.Err("ARGUMENTS", "--for requires --sudo or --root")
	}
	if s.flags["sudo-revoke"] != "" {
		if wantSudo || s.flags["ssh"] != "" || s.flags["ssh-config"] != "" || s.flags["tty"] != "" || s.parsed.remoteArgs != nil || (s.target != "" && s.target != "revoke") {
			return model.Err("ARGUMENTS", "--sudo-revoke cannot be combined with connection, elevation or command options")
		}
		return nil
	}
	if s.target != "" && (s.parsed.remoteArgs != nil || s.flags["tty"] != "") {
		return model.Err("ARGUMENTS", "SSH configuration cannot run a command or allocate a terminal")
	}
	switch s.target {
	case "", "enable":
		if s.flags["ssh"] != "" && wantSudo {
			return model.Err("ARGUMENTS", "--sudo and --root apply to Hostlier-managed SSH accounts; connect directly with --ssh root@HOST instead")
		}
		return nil
	case "configure":
		if wantSudo {
			return model.Err("ARGUMENTS", "server ssh configure cannot be combined with --sudo, --root, --for or --sudo-revoke")
		}
		return nil
	case "revoke":
		if s.flags["root"] != "" || s.flags["for"] != "" {
			return model.Err("ARGUMENTS", "Use server ssh revoke --sudo (or --sudo-revoke) to drop sudo only, or server ssh revoke to remove SSH access")
		}
		return nil
	default:
		return model.Err("ARGUMENTS", "Use server ssh [--server PROFILE] [--root|--sudo [--for 1h]] [-- COMMAND ARG...] or server ssh configure --ssh USER@HOST")
	}
}

// requestedSSHSudoDuration parses an optional --for duration for managed sudo elevation.
func (s *session) requestedSSHSudoDuration(wantSudo bool) (time.Duration, error) {
	if !wantSudo {
		return 0, nil
	}
	if raw := strings.TrimSpace(s.flags["for"]); raw != "" {
		d, err := parseDuration(raw)
		if err != nil {
			return 0, model.Err("ARGUMENTS", "--for must be a valid duration between 1m and 24h (e.g. 30m, 1h)")
		}
		if d < model.MinSSHSudoDuration || d > model.MaxSSHSudoDuration {
			return 0, model.Err("ARGUMENTS", "SSH sudo --for must be between 1m and 24h")
		}
		return d, nil
	}
	return model.DefaultSSHSudoDuration, nil
}

// needsSudoGrant reports whether a fresh controller-approved sudo grant is needed before connecting.
func (s *session) needsSudoGrant(connection client.SSHConnection) bool {
	if s.flags["for"] != "" {
		return true
	}
	now := time.Now()
	if s.options.Now != nil {
		now = s.options.Now()
	}
	return connection.SudoExpiresAt <= now.Add(time.Minute).UnixMilli()
}

// savedSSHConnection selects profile/box metadata without loading Hostlier credentials.
func (s *session) savedSSHConnection() (string, string, client.SSHConnection, error) {
	p, err := s.store.List()
	if err != nil {
		return "", "", client.SSHConnection{}, err
	}
	name, box := p.Current, p.CurrentHost
	if selected := s.flags["server"]; selected != "" {
		name, box, _ = strings.Cut(selected, "/")
	}
	if _, ok := p.Servers[name]; !ok {
		return "", "", client.SSHConnection{}, model.Err("PROFILE_UNKNOWN", "Select a saved server profile")
	}
	key := name
	if box != "" {
		key += "/" + box
	}
	return name, box, p.SSH[key], nil
}

// validateSSHConnection prevents option injection and explains legacy profiles clearly.
func validateSSHConnection(c client.SSHConnection) error {
	if c.Destination == "" {
		return model.Err("SSH_NOT_CONFIGURED", "No saved SSH setup connection; run hostlier server ssh configure --ssh USER@HOST")
	}
	if len(c.Destination) > 255 || !sshDestination.MatchString(c.Destination) {
		return model.Err("ARGUMENTS", "SSH requires a hostname, SSH alias, or USER@HOST")
	}
	// Validate every configured value at this trust boundary.
	for _, path := range []string{c.ConfigFile, c.IdentityFile, c.KnownHostsFile} {
		if strings.ContainsAny(path, "\x00\r\n\"") {
			return model.Err("ARGUMENTS", "Invalid SSH file path")
		}
	}
	if c.Port < 0 || c.Port > 65535 {
		return model.Err("ARGUMENTS", "Invalid SSH port")
	}
	return nil
}

// shellSSHArguments preserves native host verification and quotes every remote argument.
func (s *session) shellSSHArguments(c client.SSHConnection) []string {
	args := nativeSSHArguments(c.ConfigFile, s.interactive, s.flags["tty"] != "" || (len(s.parsed.remoteArgs) == 0 && s.interactive))
	// Managed enrollment supplies an authenticated pin; never fall back to trusting an unknown key.
	if c.Managed {
		args[1] = "StrictHostKeyChecking=yes"
	}
	if c.IdentityFile != "" {
		args = append(args, "-i", c.IdentityFile, "-o", "IdentitiesOnly=yes")
	}
	if c.KnownHostsFile != "" {
		args = append(args, "-o", fmt.Sprintf("UserKnownHostsFile=%q", c.KnownHostsFile), "-o", "GlobalKnownHostsFile="+os.DevNull)
	}
	if c.Port != 0 {
		args = append(args, "-p", fmt.Sprint(c.Port))
	}
	args = append(args, "--", c.Destination)
	remoteArgs := s.parsed.remoteArgs
	if s.flags["root"] != "" {
		if len(remoteArgs) == 0 {
			remoteArgs = []string{"sudo", "-i"}
		} else {
			remoteArgs = append([]string{"sudo", "--"}, remoteArgs...)
		}
	}
	if len(remoteArgs) > 0 {
		quoted := make([]string, len(remoteArgs))
		// Validate every configured value at this trust boundary.
		for i, arg := range remoteArgs {
			quoted[i] = quoteSSHArgument(arg)
		}
		args = append(args, strings.Join(quoted, " "))
	}
	return args
}

// sshProcessResult distinguishes connection/command failure from cancellation.
func sshProcessResult(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var status *exec.ExitError
	if errors.As(err, &status) {
		return &SSHExitError{Code: status.ExitCode()}
	}
	return err
}

// configureShell saves explicit transport metadata without installing credentials or changing a server.
func (s *session) configureShell(profile, box string, connection client.SSHConnection) error {
	if err := validateSSHConnection(connection); err != nil {
		return err
	}
	if err := s.store.SaveSSH(profile, box, connection); err != nil {
		return err
	}
	return s.print(map[string]any{"configured": true, "server": profile, "box": box, "ssh": connection})
}

// sshConfigPath preserves relative setup configuration after the CLI changes working directory.
func (s *session) sshConfigPath() string {
	path := s.flags["ssh-config"]
	if path != "" && !filepath.IsAbs(path) {
		return filepath.Join(s.cwd, path)
	}
	return path
}

// overrideShellConnection applies explicit native transport options without modifying saved state.
func (s *session) overrideShellConnection(connection client.SSHConnection) client.SSHConnection {
	// Explicit overrides use the existing setup option names.
	if s.flags["ssh"] != "" {
		connection = client.SSHConnection{Destination: s.flags["ssh"]}
	}
	if s.flags["ssh-config"] != "" {
		connection.ConfigFile = s.sshConfigPath()
	}
	return connection
}
