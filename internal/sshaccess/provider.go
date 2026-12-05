package sshaccess

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
	StateDir string
	mu       sync.Mutex
}

// account is a durable ownership record; ambiguous or foreign accounts are never adopted.
type account struct {
	User      string
	UID       int
	PublicKey string
}

const homes = "/var/lib/hostlier-shells"

// Grant creates a non-sudo user or rotates only the key of a previously owned account.
func (p *Provider) Grant(ctx context.Context, actor string, input model.SSHAccessRequest) (model.SSHAccess, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	public, fingerprint, err := sshidentity.PublicKey(input.PublicKey)
	if err != nil {
		return model.SSHAccess{}, err
	}
	if err = p.prepare(); err != nil {
		return model.SSHAccess{}, err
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
	if err = atomic(filepath.Join(home, ".ssh", "authorized_keys"), []byte("restrict,pty "+public+"\n"), 0644); err != nil {
		return model.SSHAccess{}, err
	}
	a.PublicKey = public
	if err = p.save(a); err != nil {
		_ = os.Remove(filepath.Join(home, ".ssh", "authorized_keys"))
		return model.SSHAccess{}, err
	}
	return model.SSHAccess{User: name, Port: port, HostKey: hostKey, Fingerprint: fingerprint}, nil
}

// Revoke removes login authority and terminates processes without deleting retained user data.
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
	f, err := os.CreateTemp(filepath.Dir(path), ".ssh-access-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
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
	if err = os.Rename(f.Name(), path); err != nil {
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
