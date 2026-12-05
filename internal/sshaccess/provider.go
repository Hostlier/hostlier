package sshaccess

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"hostlier/internal/model"
	"hostlier/internal/sshidentity"
)

// Provider keeps account ownership records private and outside the user's writable workspace.
type Provider struct {
	StateDir   string
	Now        func() time.Time
	SudoersDir string
	mu         sync.Mutex
}

// account is a durable ownership record; ambiguous or foreign accounts are never adopted.
type account struct {
	User          string
	UID           int
	PublicKey     string
	SudoExpiresAt int64 `json:"SudoExpiresAt,omitempty"`
}

const (
	homes             = "/var/lib/hostlier-shells"
	defaultSudoersDir = "/etc/sudoers.d"
)

var managedUserRE = regexp.MustCompile(`^hlssh-[0-9a-f]{16}$`)

// Grant creates a managed SSH user or rotates its key, optionally enabling bounded temporary sudo.
func (p *Provider) Grant(ctx context.Context, actor string, input model.SSHAccessRequest) (model.SSHAccess, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	public, fingerprint, err := sshidentity.PublicKey(input.PublicKey)
	if err != nil {
		return model.SSHAccess{}, err
	}
	sudoDuration, err := input.SudoDuration()
	if err != nil {
		return model.SSHAccess{}, err
	}
	if err = p.prepare(); err != nil {
		return model.SSHAccess{}, err
	}
	var visudo string
	if input.Sudo {
		if visudo, err = p.validateSudoHost(); err != nil {
			return model.SSHAccess{}, err
		}
	}
	name := sshidentity.UserName(actor)
	hostKey, port, err := inspectSSHD(ctx, name)
	if err != nil {
		return model.SSHAccess{}, err
	}
	a, err := p.account(ctx, name)
	if err != nil {
		return model.SSHAccess{}, err
	}
	if err = prepareWorkspace(a); err != nil {
		return model.SSHAccess{}, err
	}
	home := filepath.Join(homes, name)
	// An explicit revocation disables the shell; a fresh approved grant may re-enable it.
	if _, err = command(ctx, "/usr/sbin/usermod", "--lock", "--shell", managedLoginShell(), name); err != nil {
		return model.SSHAccess{}, err
	}
	var sudoExpiresAt int64
	if input.Sudo {
		expires := p.now().Add(sudoDuration).UTC()
		if err = p.installSudoers(ctx, visudo, name, expires); err != nil {
			return model.SSHAccess{}, err
		}
		sudoExpiresAt = expires.UnixMilli()
	} else if err = p.removeSudoers(name); err != nil {
		return model.SSHAccess{}, err
	}
	if err = atomic(filepath.Join(home, ".ssh", "authorized_keys"), []byte("restrict,pty "+public+"\n"), 0644); err != nil {
		if input.Sudo {
			_ = p.removeSudoers(name)
		}
		return model.SSHAccess{}, err
	}
	a.PublicKey = public
	a.SudoExpiresAt = sudoExpiresAt
	if err = p.save(a); err != nil {
		_ = os.Remove(filepath.Join(home, ".ssh", "authorized_keys"))
		_ = p.removeSudoers(name)
		return model.SSHAccess{}, err
	}
	return model.SSHAccess{
		User:          name,
		Port:          port,
		HostKey:       hostKey,
		Fingerprint:   fingerprint,
		Sudo:          input.Sudo,
		SudoExpiresAt: sudoExpiresAt,
	}, nil
}

// Revoke removes login authority, sudo elevation and terminates processes without deleting retained user data.
func (p *Provider) Revoke(ctx context.Context, actor string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	// Revocation must verify the same protected root installation as enrollment.
	if err := p.prepare(); err != nil {
		return err
	}
	name := sshidentity.UserName(actor)
	a, err := p.read(name)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = verifyAccountIdentity(ctx, a); err != nil {
		return err
	}
	if err = p.clearSudoLocked(&a); err != nil {
		return err
	}
	home := filepath.Join(homes, name)
	if err = atomic(filepath.Join(home, ".ssh", "authorized_keys"), nil, 0644); err != nil {
		return err
	}
	if _, err = command(ctx, "/usr/sbin/usermod", "--shell", "/usr/sbin/nologin", name); err != nil {
		return err
	}
	_, err = command(ctx, "/usr/bin/pkill", "-KILL", "-u", strconv.Itoa(a.UID))
	// pkill returns one when the account has no remaining processes.
	if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
		err = nil
	}
	return err
}

// RevokeSudo removes temporary root elevation for actor while keeping unprivileged SSH login intact.
func (p *Provider) RevokeSudo(ctx context.Context, actor string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.prepare(); err != nil {
		return err
	}
	name := sshidentity.UserName(actor)
	a, err := p.read(name)
	if os.IsNotExist(err) {
		return p.removeSudoers(name)
	}
	if err != nil {
		return err
	}
	if err = verifyAccountIdentity(ctx, a); err != nil {
		return err
	}
	return p.clearSudoLocked(&a)
}

// SweepExpiredSudo removes any expired (or orphaned) Hostlier-managed sudoers drop-ins.
func (p *Provider) SweepExpiredSudo(ctx context.Context, now time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	dir := filepath.Join(p.StateDir, "ssh-access")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var firstErr error
	nowMs := now.UnixMilli()
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), ".json")
		if !managedUserRE.MatchString(name) {
			continue
		}
		a, err := p.read(name)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if a.SudoExpiresAt > 0 && nowMs < a.SudoExpiresAt {
			continue
		}
		if err := p.clearSudoLocked(&a); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// clearSudoLocked deletes a managed user's sudoers drop-in and clears persisted sudo expiry metadata.
func (p *Provider) clearSudoLocked(a *account) error {
	if err := p.removeSudoers(a.User); err != nil {
		return err
	}
	if a.SudoExpiresAt != 0 {
		a.SudoExpiresAt = 0
		return p.save(*a)
	}
	return nil
}

// prepare refuses unsupported or unprotected installations before modifying host accounts.
func (p *Provider) prepare() error {
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		return model.Err("SSH_UNAVAILABLE", "Managed SSH requires a root Linux controller")
	}
	if err := secureDirectory(filepath.Join(p.StateDir, "ssh-access"), 0700); err != nil {
		return err
	}
	return secureDirectory(homes, 0755)
}

// account creates only absent identities; uncertain partial creation requires administrator review.
func (p *Provider) account(ctx context.Context, name string) (account, error) {
	a, err := p.read(name)
	if err == nil {
		return a, verifyAccount(ctx, a)
	}
	if !os.IsNotExist(err) {
		return a, err
	}
	if _, err := command(ctx, "/usr/bin/id", "-u", name); err == nil {
		return a, model.Err("SSH_ACCOUNT", "Existing unowned SSH account requires administrator review")
	}
	home := filepath.Join(homes, name)
	if _, err := os.Lstat(home); !os.IsNotExist(err) {
		return a, model.Err("SSH_ACCOUNT", "Existing SSH home requires administrator review")
	}
	if _, err := command(ctx, "/usr/sbin/useradd", "--create-home", "--user-group", "--shell", "/usr/sbin/nologin", "--home-dir", home, name); err != nil {
		return a, err
	}
	raw, err := command(ctx, "/usr/bin/id", "-u", name)
	if err != nil {
		return a, err
	}
	uid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || uid < 1000 {
		return a, model.Err("SSH_ACCOUNT", "Invalid dedicated SSH account")
	}
	// No key is installed until its exact Linux UID has a durable controller-owned record.
	a = account{User: name, UID: uid}
	if err = os.Chown(home, 0, 0); err != nil {
		return a, err
	}
	return a, p.save(a)
}

// verifyAccount rejects UID replacement, privilege-bearing supplementary groups and moved homes.
func verifyAccount(ctx context.Context, a account) error {
	// Group changes block new grants, but must not prevent revoking an existing credential.
	if err := verifyAccountIdentity(ctx, a); err != nil {
		return err
	}
	groups, err := command(ctx, "/usr/bin/id", "-Gn", a.User)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(groups)) != a.User {
		return model.Err("SSH_ACCOUNT", "Dedicated SSH account must have only its own group")
	}
	return nil
}

// command bounds fixed native administrator operations and never invokes a shell.
func command(ctx context.Context, path string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, path, args...).Output()
}

// read rejects account records that could have been replaced by the shell user.
func (p *Provider) read(name string) (account, error) {
	var a account
	path := filepath.Join(p.StateDir, "ssh-access", name+".json")
	info, err := os.Lstat(path)
	if err != nil {
		return a, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 4096 {
		return a, model.Err("SSH_ACCOUNT", "Unsafe SSH ownership record")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return a, err
	}
	if json.Unmarshal(raw, &a) != nil || a.User != name {
		return a, model.Err("SSH_ACCOUNT", "Invalid SSH ownership record")
	}
	return a, nil
}

// save publishes account ownership before allowing a native SSH login.
func (p *Provider) save(a account) error {
	raw, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return atomic(filepath.Join(p.StateDir, "ssh-access", a.User+".json"), raw, 0600)
}

// atomic replaces only a controller-owned directory entry and syncs complete bytes before publication.
func atomic(path string, data []byte, mode os.FileMode) error {
	return atomicValidated(path, data, mode, nil)
}

// atomicValidated writes a dot-prefixed temp file, optionally validates it, and atomically publishes it.
func atomicValidated(path string, data []byte, mode os.FileMode, validate func(string) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".ssh-access-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(mode); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if validate != nil {
		if err = validate(tmp); err != nil {
			return err
		}
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// secureDirectory rejects links and writable ancestors before trusting root execution paths.
func secureDirectory(path string, mode os.FileMode) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("absolute SSH directory required")
	}
	parent := filepath.Dir(path)
	if parent != path {
		if err := protectedDirectory(parent); err != nil {
			return err
		}
	}
	if err := os.Mkdir(path, mode); err != nil && !os.IsExist(err) {
		return err
	}
	if err := protectedDirectory(path); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

// protectedDirectory checks every ancestor without following directory symlinks.
func protectedDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 0 || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return model.Err("SSH_PATH", "SSH directories must be protected from other users")
	}
	// An unprivileged controller cannot provision accounts; Linux ownership is checked by the host helper.
	parent := filepath.Dir(path)
	if parent != path {
		return protectedDirectory(parent)
	}
	return nil
}

// prepareWorkspace separates root-owned login authority from user-owned working files.
func prepareWorkspace(a account) error {
	// A root-owned home prevents the shell user from replacing its authorized_keys directory.
	home := filepath.Join(homes, a.User)
	if err := secureDirectory(home, 0755); err != nil {
		return err
	}
	if err := secureDirectory(filepath.Join(home, ".ssh"), 0755); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(home, "work"), 0700); err != nil {
		return err
	}
	workInfo, err := os.Lstat(filepath.Join(home, "work"))
	if err != nil || !workInfo.IsDir() {
		return model.Err("SSH_PATH", "Unsafe SSH workspace")
	}
	if err := os.Chown(filepath.Join(home, "work"), a.UID, -1); err != nil {
		return err
	}
	if err := atomic(filepath.Join(home, ".bash_profile"), []byte(managedBashProfile), 0644); err != nil {
		return err
	}
	return nil
}

const managedBashProfile = `# Managed by Hostlier for interactive login shells.
case $- in
  *i*)
    if [ -r "$HOME/.bashrc" ]; then
      . "$HOME/.bashrc"
    fi
    export HISTFILE="$HOME/work/.bash_history"
    if [ -d "$HOME/work" ] && [ "$PWD" = "$HOME" ]; then
      cd "$HOME/work" || true
    fi
    ;;
esac
`

// managedLoginShell prefers bash for interactive line editing and falls back to /bin/sh.
func managedLoginShell() string {
	shells, err := os.ReadFile("/etc/shells")
	hasShellsFile := err == nil
	return selectLoginShell(string(shells), hasShellsFile, isExecutableFile)
}

// selectLoginShell picks the first allowed executable interactive shell, falling back to /bin/sh.
func selectLoginShell(etcShells string, hasShellsFile bool, executable func(string) bool) string {
	allowed := map[string]bool{}
	if hasShellsFile {
		for _, line := range strings.Split(etcShells, "\n") {
			entry := strings.TrimSpace(line)
			if entry == "" || strings.HasPrefix(entry, "#") {
				continue
			}
			allowed[entry] = true
		}
	}
	for _, candidate := range []string{"/bin/bash", "/usr/bin/bash"} {
		if !executable(candidate) {
			continue
		}
		if hasShellsFile && !allowed[candidate] {
			continue
		}
		return candidate
	}
	return "/bin/sh"
}

// isExecutableFile reports whether path resolves to a regular executable file.
func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0
}

// now returns the configured clock or the wall clock.
func (p *Provider) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// sudoersDir returns the configured sudoers.d directory or the Linux default.
func (p *Provider) sudoersDir() string {
	if p.SudoersDir != "" {
		return p.SudoersDir
	}
	return defaultSudoersDir
}

// sudoersFilePath validates a managed SSH account name and returns its sudoers.d drop-in path.
func sudoersFilePath(dir, user string) (string, error) {
	if !managedUserRE.MatchString(user) {
		return "", model.Err("SSH_ACCOUNT", "Invalid managed SSH account name")
	}
	return filepath.Join(dir, "hostlier-ssh-"+user), nil
}

// formatSudoersRule renders a minimal sudoers drop-in granting passwordless root to one managed user.
func formatSudoersRule(user string, expires time.Time) (string, error) {
	if !managedUserRE.MatchString(user) {
		return "", model.Err("SSH_ACCOUNT", "Invalid managed SSH account name")
	}
	return fmt.Sprintf("# Managed by Hostlier (expires %s)\n%s ALL=(ALL:ALL) NOPASSWD: ALL\n", expires.UTC().Format(time.RFC3339), user), nil
}

// validateSudoHost verifies sudo, visudo and a root-protected sudoers.d directory before granting elevation.
func (p *Provider) validateSudoHost() (string, error) {
	if findExecutable("/usr/bin/sudo", "/bin/sudo") == "" {
		return "", model.Err("SSH_SUDO_UNAVAILABLE", "sudo is not installed on this server")
	}
	visudo := findExecutable("/usr/sbin/visudo", "/usr/bin/visudo")
	if visudo == "" {
		return "", model.Err("SSH_SUDO_UNAVAILABLE", "visudo is not installed on this server")
	}
	if err := protectedDirectory(p.sudoersDir()); err != nil {
		return "", model.Err("SSH_SUDO_UNAVAILABLE", "Protected /etc/sudoers.d directory is required for sudo access")
	}
	return visudo, nil
}

// installSudoers validates a temporary sudoers drop-in with visudo before atomically publishing it.
func (p *Provider) installSudoers(ctx context.Context, visudo, user string, expires time.Time) error {
	target, err := sudoersFilePath(p.sudoersDir(), user)
	if err != nil {
		return err
	}
	rule, err := formatSudoersRule(user, expires)
	if err != nil {
		return err
	}
	return atomicValidated(target, []byte(rule), 0440, func(tmp string) error {
		if _, err := command(ctx, visudo, "-cf", tmp); err != nil {
			return model.Err("SSH_SUDO_UNAVAILABLE", "Sudoers validation failed")
		}
		return nil
	})
}

// removeSudoers deletes a managed user's sudoers.d drop-in if present.
func (p *Provider) removeSudoers(user string) error {
	target, err := sudoersFilePath(p.sudoersDir(), user)
	if err != nil {
		return err
	}
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// findExecutable returns the first existing executable path from candidates.
func findExecutable(candidates ...string) string {
	for _, candidate := range candidates {
		if isExecutableFile(candidate) {
			return candidate
		}
	}
	return ""
}

// verifyAccountIdentity prevents revocation from killing a replacement or foreign Linux identity.
func verifyAccountIdentity(ctx context.Context, a account) error {
	raw, err := command(ctx, "/usr/bin/getent", "passwd", a.User)
	if err != nil {
		return err
	}
	parts := strings.Split(strings.TrimSpace(string(raw)), ":")
	if len(parts) != 7 || parts[2] != strconv.Itoa(a.UID) || a.UID < 1000 || parts[5] != filepath.Join(homes, a.User) {
		return model.Err("SSH_ACCOUNT", "Dedicated SSH account has changed; administrator review required")
	}
	return nil
}
