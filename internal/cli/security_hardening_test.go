package cli

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hostlier/internal/client"
)

func TestValidatePairingURLRejectsForeignOrigin(t *testing.T) {
	if err := validatePairingURL("https://controller.example.com/connect?request=abc", "https://controller.example.com"); err != nil {
		t.Fatalf("same-origin pairing URL rejected: %v", err)
	}
	for _, bad := range []string{
		"https://evil.example/connect?request=abc",
		"http://controller.example.com/connect?request=abc",
		"https://user:pass@controller.example.com/connect?request=abc",
		"file:///etc/passwd",
	} {
		if err := validatePairingURL(bad, "https://controller.example.com"); err == nil {
			t.Fatalf("unsafe pairing URL accepted: %s", bad)
		}
	}
}

func TestOpenDeployConsentRequiresExplicitEngineOrigin(t *testing.T) {
	s := &session{interactive: true, command: "deploy"}
	target, _ := url.Parse("https://engine.example.com/oauth/authorize?state=1")
	if !s.openDeployConsent(target, "https://engine.example.com") {
		t.Fatal("matching configured HTTPS engine rejected")
	}
	if s.openDeployConsent(target, "") || s.openDeployConsent(target, nil) {
		t.Fatal("empty engine URL allowed arbitrary HTTPS consent launch")
	}
	foreign, _ := url.Parse("https://evil.example/oauth/authorize?state=1")
	if s.openDeployConsent(foreign, "https://engine.example.com") {
		t.Fatal("mismatched engine origin accepted")
	}
}

func TestServerSSHQuotesKnownHostsAndRejectsQuotes(t *testing.T) {
	s := &session{flags: map[string]string{}}
	conn := client.SSHConnection{
		Destination:    "ops@example.com",
		KnownHostsFile: "/Users/test user/known_hosts",
	}
	if err := validateSSHConnection(conn); err != nil {
		t.Fatalf("valid path with space rejected: %v", err)
	}
	args := s.shellSSHArguments(conn)
	found := false
	for _, arg := range args {
		if arg == `UserKnownHostsFile="/Users/test user/known_hosts"` {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected quoted UserKnownHostsFile in args, got %v", args)
	}
	conn.KnownHostsFile = `/tmp/bad"path`
	if err := validateSSHConnection(conn); err == nil {
		t.Fatal("double quote in SSH path was accepted")
	}
}

func TestWriteMinionFunctionContextEscapesEntryImport(t *testing.T) {
	root := t.TempDir()
	entry := filepath.Join(root, `weird"name.mjs`)
	if err := os.WriteFile(entry, []byte("export default () => ({ ok: true });\n"), 0600); err != nil {
		t.Fatal(err)
	}
	outDir := t.TempDir()
	if err := writeMinionFunctionContext(root, entry, outDir); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(outDir, "server.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `import * as userMod from "./weird\"name.mjs";`) {
		t.Fatalf("entry import was not safely JSON-escaped: %s", string(raw))
	}
}
