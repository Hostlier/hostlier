package cli

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/pem"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	"hostlier/internal/client"
	"hostlier/internal/fsguard"
	"hostlier/internal/model"
	"hostlier/internal/sshidentity"
)

// connectManagedProfile connects to a direct controller profile and verifies an optional capability.
func (s *session) connectManagedProfile(profile, feature string) error {
	s.flags["server"] = profile
	if err := s.connectRemote(); err != nil {
		return err
	}
	if feature != "" {
		return s.requireControllerCapability(feature)
	}
	return nil
}

// enrollShell requests an approved managed SSH account (optionally with temporary sudo) through the existing controller login.
func (s *session) enrollShell(profile, box string, sudo bool, sudoDuration time.Duration) (client.SSHConnection, error) {
	if box != "" {
		return client.SSHConnection{}, model.Err("SSH_NOT_CONFIGURED", "For fleet boxes reuse setup SSH with server ssh configure --ssh USER@HOST; managed enrollment requires a direct controller profile")
	}
	feature := "sshAccess"
	if sudo {
		feature = "sshSudo"
	}
	if err := s.connectManagedProfile(profile, feature); err != nil {
		return client.SSHConnection{}, err
	}
	p, err := s.store.List()
	if err != nil {
		return client.SSHConnection{}, err
	}
	identity := p.Servers[profile]
	keyPath, err := s.shellIdentityPath(identity)
	if err != nil {
		return client.SSHConnection{}, err
	}
	public, err := shellPublicKey(keyPath)
	if err != nil {
		return client.SSHConnection{}, err
	}
	req := model.SSHAccessRequest{PublicKey: public}
	if sudo {
		req.Sudo = true
		req.SudoDurationSeconds = int64(sudoDuration / time.Second)
	}
	var access model.SSHAccess
	if err = s.request("POST", "/v1/controller/ssh", req, &access); err != nil {
		return client.SSHConnection{}, err
	}
	connection, err := shellConnection(identity, keyPath, public, access)
	if err != nil {
		return connection, err
	}
	if err = s.store.SaveSSH(profile, "", connection); err != nil {
		return connection, err
	}
	return connection, nil
}

// shellPublicKey creates one protected local identity or reuses its existing private key.
func shellPublicKey(path string) (string, error) {
	info, err := os.Lstat(path)
	if err == nil {
		private, err := fsguard.OwnerOnly(path, info)
		// Group, other or (on Windows) non-owner access means the key may have leaked.
		if err != nil || !info.Mode().IsRegular() || !private {
			return "", model.Err("SSH_KEY", "SSH private key must be a private regular file")
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		signer, err := ssh.ParsePrivateKey(raw)
		if err != nil {
			return "", model.Err("SSH_KEY", "Cannot read managed SSH key")
		}
		return string(ssh.MarshalAuthorizedKey(signer.PublicKey())), nil
	}
	if !os.IsNotExist(err) {
		return "", err
	}
	return createShellKey(path)
}

// createShellKey writes only to a new owner-only file; existing identities are never overwritten.
func createShellKey(path string) (string, error) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	// Windows ignores the mode above, so restrict access before any secret bytes are written.
	if err = fsguard.RestrictToOwner(path, false); err != nil {
		f.Close()
		os.Remove(path)
		return "", err
	}
	_, err = f.Write(pem.EncodeToMemory(block))
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		return "", err
	}
	return string(ssh.MarshalAuthorizedKey(key)), nil
}

// revokeShellSudo removes temporary sudo elevation while keeping managed unprivileged SSH access active.
func (s *session) revokeShellSudo(profile, box string, connection client.SSHConnection) error {
	if box != "" || !connection.Managed {
		return model.Err("SSH_NOT_MANAGED", "Only controller-provisioned SSH sudo elevation can be revoked here")
	}
	if err := s.connectManagedProfile(profile, "sshSudo"); err != nil {
		return err
	}
	if err := s.request("DELETE", "/v1/controller/ssh/sudo", nil, nil); err != nil {
		return err
	}
	connection.SudoExpiresAt = 0
	if err := s.store.SaveSSH(profile, "", connection); err != nil {
		return err
	}
	return s.print(map[string]bool{"sudoRevoked": true})
}

// revokeShell closes managed access through the approved API without needing a working SSH login.
func (s *session) revokeShell(profile, box string, connection client.SSHConnection) error {
	if box != "" || !connection.Managed {
		return model.Err("SSH_NOT_MANAGED", "Only controller-provisioned SSH access can be revoked here")
	}
	if err := s.connectManagedProfile(profile, ""); err != nil {
		return err
	}
	if err := s.request("DELETE", "/v1/controller/ssh", nil, nil); err != nil {
		return err
	}
	if err := s.store.SaveSSH(profile, "", client.SSHConnection{}); err != nil {
		return err
	}
	return s.print(map[string]bool{"revoked": true})
}

// shellIdentityPath keeps per-device private keys inside a protected, non-symlink directory.
func (s *session) shellIdentityPath(identity client.Profile) (string, error) {
	dir := filepath.Join(s.store.Home, "ssh")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", model.Err("SSH_KEY", "SSH key directory cannot be a symlink")
	}
	if err := fsguard.RestrictToOwner(dir, true); err != nil {
		return "", err
	}
	return filepath.Join(dir, fmt.Sprintf("%x", sha256.Sum256([]byte(identity.URL+"|"+identity.ClientID)))), nil
}

// shellConnection binds the granted user and host-key pin to the enrolled controller identity.
func shellConnection(identity client.Profile, keyPath, public string, access model.SSHAccess) (client.SSHConnection, error) {
	if err := validateShellGrant(identity, public, access); err != nil {
		return client.SSHConnection{}, err
	}
	hostKey, _, err := sshidentity.PublicKey(access.HostKey)
	if err != nil {
		return client.SSHConnection{}, err
	}
	origin, err := url.Parse(identity.URL)
	if err != nil || origin.Hostname() == "" {
		return client.SSHConnection{}, model.Err("SSH_PROTOCOL", "Invalid controller origin")
	}
	host := origin.Hostname()
	known := keyPath + ".known_hosts"
	if err = writeShellHostPin(known, []byte(knownhosts.Normalize(net.JoinHostPort(host, strconv.Itoa(access.Port)))+" "+hostKey+"\n")); err != nil {
		return client.SSHConnection{}, err
	}
	destination := host
	if net.ParseIP(host) != nil && net.ParseIP(host).To4() == nil {
		destination = "[" + host + "]"
	}
	return client.SSHConnection{Destination: access.User + "@" + destination, IdentityFile: keyPath, KnownHostsFile: known, Port: access.Port, Managed: true, SudoExpiresAt: access.SudoExpiresAt}, nil
}

// writeShellHostPin atomically replaces a public host pin without following an existing file link.
func writeShellHostPin(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".hostkey-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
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
	return os.Rename(f.Name(), path)
}

// validateShellGrant prevents a response for another key or Linux account from becoming local SSH authority.
func validateShellGrant(identity client.Profile, public string, access model.SSHAccess) error {
	_, fingerprint, err := sshidentity.PublicKey(public)
	if err != nil {
		return err
	}
	if access.Fingerprint != fingerprint || access.User != sshidentity.UserName(identity.ClientID) || access.Port < 1 || access.Port > 65535 {
		return model.Err("SSH_PROTOCOL", "Controller returned an invalid SSH account")
	}
	return nil
}
