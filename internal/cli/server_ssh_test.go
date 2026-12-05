package cli

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/crypto/ssh"
	"hostlier/internal/model"
	"hostlier/internal/sshidentity"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hostlier/internal/client"
)

// TestShellSSHStreamsAndQuotes exercises native process IO, remote option parsing and exit status.
func TestShellSSHStreamsAndQuotes(t *testing.T) {
	home := t.TempDir()
	store := client.NewStore(home)
	if err := store.Save("prod", "https://prod.example.com", "device", "token"); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveSSH("prod", "", client.SSHConnection{Destination: "admin@fixture"}); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	// The fixture executes only the final remote command, exactly as an SSH server's shell does.
	script := "#!/bin/sh\nfor arg do last=$arg; done\nexec /bin/sh -c \"$last\"\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	var out, stderr bytes.Buffer
	args := []string{"server", "ssh", "--", "printf", "%s\\n", "a b", "$(exit 91)", "'quoted'", "--help", "--server", "other"}
	err := RunWithOptions(context.Background(), args, strings.NewReader(""), &out, &stderr, Options{Home: home})
	if err != nil || out.String() != "a b\n$(exit 91)\n'quoted'\n--help\n--server\nother\n" {
		t.Fatal(err, out.String(), stderr.String())
	}
	out.Reset()
	stderr.Reset()
	err = RunWithOptions(context.Background(), []string{"server", "ssh", "--", "sh", "-c", "cat; printf diagnostic >&2; exit 42"}, strings.NewReader("payload"), &out, &stderr, Options{Home: home})
	var status *SSHExitError
	if !errors.As(err, &status) || status.Code != 42 || out.String() != "payload" || stderr.String() != "diagnostic" {
		t.Fatal(err, out.String(), stderr.String())
	}
}

// TestShellSSHSelectionPreservesFleetTarget ensures a selected box never falls back to its master.
func TestShellSSHSelectionPreservesFleetTarget(t *testing.T) {
	store := client.NewStore(t.TempDir())
	if err := store.Save("prod", "https://prod.example.com", "device", "token"); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveSSH("prod", "", client.SSHConnection{Destination: "root@master"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveSSH("prod", "box", client.SSHConnection{Destination: "admin@box"}); err != nil {
		t.Fatal(err)
	}
	if err := store.UseHost("prod", "box"); err != nil {
		t.Fatal(err)
	}
	// Exercise each independent SSH input or selection case.
	for _, selection := range []string{"", "prod", "prod/box"} {
		s := newSession(context.Background(), arguments{args: []string{"server", "ssh"}, flags: map[string]string{"server": selection}}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, Options{Home: store.Home})
		_, box, connection, err := s.savedSSHConnection()
		want := "admin@box"
		if selection == "prod" {
			want = "root@master"
		}
		if err != nil || connection.Destination != want || !validFixtureBox(selection, box) {
			t.Fatal(selection, connection, err)
		}
	}
}

// TestShellSSHRejectsAmbiguity keeps dangerous destination syntax and dangling flags out of SSH.
func TestShellSSHRejectsAmbiguity(t *testing.T) {
	// Exercise each independent SSH input or selection case.
	for _, destination := range []string{"-oProxyCommand=evil", "user@host;evil", "user@host\nother", "$(evil)"} {
		if err := validateSSHConnection(client.SSHConnection{Destination: destination}); err == nil {
			t.Fatal(destination)
		}
	}
	// Exercise each independent SSH input or selection case.
	for _, args := range [][]string{{"server", "ssh", "--", "--help"}, {"server", "ssh", "--", "echo", "--json"}} {
		p, err := parseInvocation(args)
		if err != nil || p.flags["help"] != "" || p.flags["json"] != "" {
			t.Fatal(p, err)
		}
	}
}

// TestShellPrivateKeyIsReusedAndProtected checks that enrollment never regenerates a saved identity.
func TestShellPrivateKeyIsReusedAndProtected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "identity")
	first, err := shellPublicKey(path)
	if err != nil {
		t.Fatal(err)
	}
	second, err := shellPublicKey(path)
	if err != nil || first != second {
		t.Fatal(err)
	}
	if err = os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = shellPublicKey(path); err == nil {
		t.Fatal("accepted a public private-key file")
	}
}

// TestManagedSSHEnrollmentPinsHostKey exercises the real CLI enrollment and saved transport metadata.
func TestManagedSSHEnrollmentPinsHostKey(t *testing.T) {
	home := t.TempDir()
	store := client.NewStore(home)
	if err := store.Save("prod", "https://prod.example.com", "device", "token"); err != nil {
		t.Fatal(err)
	}
	hostPublic, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostKey, err := ssh.NewPublicKey(hostPublic)
	if err != nil {
		t.Fatal(err)
	}
	f := managedSSHRequester(hostKey)
	if _, err = invoke([]string{"server", "ssh", "enable"}, "", Options{Home: home, Client: f}); err != nil {
		t.Fatal(err)
	}
	p, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	checkManagedSSHFiles(t, p.SSH["prod"])
	if _, err = invoke([]string{"server", "ssh", "revoke"}, "", Options{Home: home, Client: f}); err != nil {
		t.Fatal(err)
	}
	p, err = store.List()
	if err != nil || len(p.SSH) != 0 {
		t.Fatal(err, p.SSH)
	}
}

// managedSSHRequester simulates signed-controller replies while retaining real CLI approval handling.
func managedSSHRequester(hostKey ssh.PublicKey) *fakeClient {
	// Keep this simulated response scoped to the SSH fixture.
	f := &fakeClient{reply: func(c call) (any, error) {
		switch c.path {
		// Return only the protocol result selected by this fixture.
		case "/v1/controller/capabilities":
			return map[string]bool{"sshAccess": true, "sshSudo": true}, nil
		// Return only the protocol result selected by this fixture.
		case "/v1/controller/ssh/sudo":
			if c.method == "DELETE" {
				return map[string]bool{"sudoRevoked": true}, nil
			}
			return nil, fmt.Errorf("unexpected method %s on %s", c.method, c.path)
		// Return only the protocol result selected by this fixture.
		case "/v1/controller/ssh":
			if c.method == "DELETE" {
				return map[string]bool{"revoked": true}, nil
			}
			raw, _ := json.Marshal(c.body)
			var input model.SSHAccessRequest
			if err := json.Unmarshal(raw, &input); err != nil {
				return nil, err
			}
			_, fingerprint, err := sshidentity.PublicKey(input.PublicKey)
			if err != nil {
				return nil, err
			}
			res := model.SSHAccess{User: sshidentity.UserName("device"), Port: 2222, HostKey: string(ssh.MarshalAuthorizedKey(hostKey)), Fingerprint: fingerprint, Sudo: input.Sudo}
			if d, err := input.SudoDuration(); err == nil && input.Sudo {
				res.SudoExpiresAt = time.Now().Add(d).UnixMilli()
			}
			return res, nil
		// Return only the protocol result selected by this fixture.
		default:
			return nil, fmt.Errorf("unexpected endpoint %s", c.path)
		}
	}}
	return f
}

// checkManagedSSHFiles verifies account binding, key privacy and host pinning independently of the requester.
func checkManagedSSHFiles(t *testing.T, connection client.SSHConnection) {
	t.Helper()
	if !connection.Managed || connection.Destination != sshidentity.UserName("device")+"@prod.example.com" || connection.Port != 2222 {
		t.Fatal(connection)
	}
	known, err := os.ReadFile(connection.KnownHostsFile)
	if err != nil || !strings.HasPrefix(string(known), "[prod.example.com]:2222 ssh-ed25519 ") {
		t.Fatal(err, string(known))
	}
	key, err := os.Stat(connection.IdentityFile)
	if err != nil || key.Mode().Perm() != 0600 {
		t.Fatal(err)
	}
}

// validFixtureBox makes the expected fleet selection explicit in the routing fixture.
func validFixtureBox(selection, box string) bool { return selection == "prod" || box == "box" }

// TestManagedSSHSudoAndRootMode verifies opt-in temporary sudo grants, root shell command wrapping, reuse and revocation.
func TestManagedSSHSudoAndRootMode(t *testing.T) {
	home := t.TempDir()
	store := client.NewStore(home)
	if err := store.Save("prod", "https://prod.example.com", "device", "token"); err != nil {
		t.Fatal(err)
	}
	hostPublic, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostKey, err := ssh.NewPublicKey(hostPublic)
	if err != nil {
		t.Fatal(err)
	}
	f := managedSSHRequester(hostKey)

	// Fake ssh prints the final remote command string so we can assert exact sudo wrapping.
	bin := t.TempDir()
	script := "#!/bin/sh\nfor arg do last=$arg; done\nprintf '%s' \"$last\"\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	opts := Options{Home: home, Client: f}

	// 1. Enable temporary sudo for 30m and persist sudoExpiresAt.
	if _, err := invoke([]string{"server", "ssh", "enable", "--sudo", "--for", "30m"}, "", opts); err != nil {
		t.Fatalf("enable --sudo failed: %v", err)
	}
	p, err := store.List()
	if err != nil || !p.SSH["prod"].Managed || p.SSH["prod"].SudoExpiresAt == 0 {
		t.Fatalf("expected persisted sudoExpiresAt, got %+v err=%v", p.SSH["prod"], err)
	}
	grantCount := 0
	for _, c := range f.calls {
		if c.method == "POST" && c.path == "/v1/controller/ssh" {
			grantCount++
			raw, _ := json.Marshal(c.body)
			var req model.SSHAccessRequest
			_ = json.Unmarshal(raw, &req)
			if !req.Sudo || req.SudoDurationSeconds != 1800 {
				t.Fatalf("expected sudo=true duration=1800, got %+v", req)
			}
		}
	}
	if grantCount != 1 {
		t.Fatalf("expected 1 sudo grant, got %d", grantCount)
	}

	// 2. `server ssh --root` reuses the active sudo grant without re-requesting approval and runs `sudo -i`.
	out, err := invoke([]string{"server", "ssh", "--root"}, "", opts)
	if err != nil {
		t.Fatalf("server ssh --root failed: %v", err)
	}
	if out != "'sudo' '-i'" {
		t.Fatalf("expected interactive root command 'sudo' '-i', got %q", out)
	}

	// 3. `server ssh --root -- id -u` wraps remote command with `sudo --`.
	out, err = invoke([]string{"server", "ssh", "--root", "--", "id", "-u"}, "", opts)
	if err != nil {
		t.Fatalf("server ssh --root -- id -u failed: %v", err)
	}
	if out != "'sudo' '--' 'id' '-u'" {
		t.Fatalf("expected root command 'sudo' '--' 'id' '-u', got %q", out)
	}

	// Still only 1 controller grant because the 30m window is active.
	postCount := 0
	for _, c := range f.calls {
		if c.method == "POST" && c.path == "/v1/controller/ssh" {
			postCount++
		}
	}
	if postCount != 1 {
		t.Fatalf("expected active sudo grant to be reused without extra POST, got %d", postCount)
	}

	// 4. Revoke sudo only via --sudo-revoke: keeps managed SSH connection intact and clears sudoExpiresAt.
	if _, err := invoke([]string{"server", "ssh", "--sudo-revoke"}, "", opts); err != nil {
		t.Fatalf("--sudo-revoke failed: %v", err)
	}
	p, err = store.List()
	if err != nil || !p.SSH["prod"].Managed || p.SSH["prod"].SudoExpiresAt != 0 {
		t.Fatalf("expected managed SSH retained with cleared sudoExpiresAt, got %+v err=%v", p.SSH["prod"], err)
	}

	// 5. After sudo revocation, `server ssh --root` requests a fresh default (1h) sudo grant.
	if _, err := invoke([]string{"server", "ssh", "--root"}, "", opts); err != nil {
		t.Fatalf("server ssh --root after revoke failed: %v", err)
	}
	postCount = 0
	for _, c := range f.calls {
		if c.method == "POST" && c.path == "/v1/controller/ssh" {
			postCount++
		}
	}
	if postCount != 2 {
		t.Fatalf("expected fresh sudo grant after revoke, got %d POSTs", postCount)
	}

	// 6. Reject invalid flag combinations.
	for _, bad := range [][]string{
		{"server", "ssh", "--for", "1h"},
		{"server", "ssh", "--sudo", "--for", "10s"},
		{"server", "ssh", "--sudo", "--for", "48h"},
		{"server", "ssh", "--root", "--ssh", "root@example.com"},
		{"server", "ssh", "--sudo-revoke", "--root"},
		{"server", "ssh", "configure", "--ssh", "root@example.com", "--sudo"},
		{"server", "ssh", "revoke", "--root"},
	} {
		if _, err := invoke(bad, "", opts); err == nil {
			t.Fatalf("expected invalid args %v to fail", bad)
		}
	}
}
