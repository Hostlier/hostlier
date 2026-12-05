package sshaccess

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSelectLoginShell(t *testing.T) {
	execSet := func(paths ...string) func(string) bool {
		present := map[string]bool{}
		for _, p := range paths {
			present[p] = true
		}
		return func(p string) bool { return present[p] }
	}

	if got := selectLoginShell("# shells\n/bin/sh\n/bin/bash\n", true, execSet("/bin/bash", "/bin/sh")); got != "/bin/bash" {
		t.Fatalf("expected /bin/bash, got %q", got)
	}
	if got := selectLoginShell("/bin/sh\n/usr/bin/bash\n", true, execSet("/usr/bin/bash", "/bin/sh")); got != "/usr/bin/bash" {
		t.Fatalf("expected /usr/bin/bash, got %q", got)
	}
	// If /etc/shells omits bash (e.g. pam_shells restriction), fall back to /bin/sh.
	if got := selectLoginShell("/bin/sh\n", true, execSet("/bin/bash", "/bin/sh")); got != "/bin/sh" {
		t.Fatalf("expected /bin/sh when bash not in /etc/shells, got %q", got)
	}
	// When /etc/shells is absent, prefer an executable bash binary.
	if got := selectLoginShell("", false, execSet("/bin/bash")); got != "/bin/bash" {
		t.Fatalf("expected /bin/bash when /etc/shells missing, got %q", got)
	}
	// When no bash is installed, fall back to /bin/sh.
	if got := selectLoginShell("/bin/sh\n/bin/bash\n", true, execSet("/bin/sh")); got != "/bin/sh" {
		t.Fatalf("expected /bin/sh fallback, got %q", got)
	}
}

func TestFormatSudoersRuleAndPath(t *testing.T) {
	user := "hlssh-0123456789abcdef"
	exp := time.Date(2026, 12, 5, 1, 0, 0, 0, time.UTC)
	rule, err := formatSudoersRule(user, exp)
	if err != nil {
		t.Fatalf("formatSudoersRule failed: %v", err)
	}
	if !strings.Contains(rule, user+" ALL=(ALL:ALL) NOPASSWD: ALL\n") {
		t.Fatalf("unexpected rule: %q", rule)
	}
	path, err := sudoersFilePath("/etc/sudoers.d", user)
	if err != nil || path != "/etc/sudoers.d/hostlier-ssh-"+user {
		t.Fatalf("unexpected path=%q err=%v", path, err)
	}
	for _, bad := range []string{"root", "ubuntu", "hlssh-short", "hlssh-0123456789abcdef\nroot", "../hlssh-0123456789abcdef"} {
		if _, err := formatSudoersRule(bad, exp); err == nil {
			t.Fatalf("expected invalid user %q to be rejected", bad)
		}
		if _, err := sudoersFilePath("/etc/sudoers.d", bad); err == nil {
			t.Fatalf("expected invalid user %q path to be rejected", bad)
		}
	}
}

func TestSweepExpiredSudo(t *testing.T) {
	stateDir := t.TempDir()
	sudoersDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(stateDir, "ssh-access"), 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	p := &Provider{StateDir: stateDir, SudoersDir: sudoersDir, Now: func() time.Time { return now }}

	expiredUser := "hlssh-aaaaaaaaaaaaaaaa"
	activeUser := "hlssh-bbbbbbbbbbbbbbbb"
	orphanUser := "hlssh-cccccccccccccccc"

	if err := p.save(account{User: expiredUser, UID: 1001, SudoExpiresAt: now.Add(-time.Minute).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if err := p.save(account{User: activeUser, UID: 1002, SudoExpiresAt: now.Add(30 * time.Minute).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if err := p.save(account{User: orphanUser, UID: 1003, SudoExpiresAt: 0}); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{expiredUser, activeUser, orphanUser} {
		f, _ := sudoersFilePath(sudoersDir, u)
		if err := os.WriteFile(f, []byte("# fixture\n"), 0440); err != nil {
			t.Fatal(err)
		}
	}

	if err := p.SweepExpiredSudo(context.Background(), now); err != nil {
		t.Fatalf("SweepExpiredSudo failed: %v", err)
	}

	expPath, _ := sudoersFilePath(sudoersDir, expiredUser)
	if _, err := os.Stat(expPath); !os.IsNotExist(err) {
		t.Fatalf("expected expired sudoers file to be removed, stat err=%v", err)
	}
	expAcc, err := p.read(expiredUser)
	if err != nil || expAcc.SudoExpiresAt != 0 {
		t.Fatalf("expected expired SudoExpiresAt cleared, got %+v err=%v", expAcc, err)
	}

	orphPath, _ := sudoersFilePath(sudoersDir, orphanUser)
	if _, err := os.Stat(orphPath); !os.IsNotExist(err) {
		t.Fatalf("expected orphan sudoers file to be removed, stat err=%v", err)
	}

	actPath, _ := sudoersFilePath(sudoersDir, activeUser)
	if _, err := os.Stat(actPath); err != nil {
		t.Fatalf("expected active sudoers file to remain, err=%v", err)
	}
	actAcc, err := p.read(activeUser)
	if err != nil || actAcc.SudoExpiresAt == 0 {
		t.Fatalf("expected active SudoExpiresAt preserved, got %+v err=%v", actAcc, err)
	}
}
