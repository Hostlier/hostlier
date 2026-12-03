package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"hostlier/internal/client"
	"hostlier/internal/model"
)

// TestTOONEncoding checks spec forms: objects, inline, tabular and list arrays, quoting and canonical numbers.
func TestTOONEncoding(t *testing.T) {
	cases := map[string]string{
		`{"name":"Ada","id":1,"active":true}`:                     "active: true\nid: 1\nname: Ada\n",
		`{"users":[{"id":1,"name":"Ada"},{"id":2,"name":"Bob"}]}`: "users[2]{id,name}:\n  1,Ada\n  2,Bob\n",
		`{"tags":["a","b"],"none":[]}`:                            "none[0]:\ntags[2]: a,b\n",
		`{"a":{"b":1}}`:                                           "a:\n  b: 1\n",
		`{"items":[{"id":1,"tags":["x"]},{"id":2}]}`:              "items[2]:\n  - id: 1\n    tags[1]: x\n  - id: 2\n",
		`{"items":[{"a":{"b":1},"c":2},{"x":1}]}`:                 "items[2]:\n  - a:\n      b: 1\n    c: 2\n  - x: 1\n",
		`[1,2]`: "[2]: 1,2\n",
		`{"f":1.50,"g":1e3,"h":-0,"i":12345678901234567890}`:        "f: 1.5\ng: 1000\nh: 0\ni: 12345678901234567890\n",
		`{"s":"a,b","n":"42","e":"","t":"true","d":"-x","c":"a:b"}`: "c: \"a:b\"\nd: \"-x\"\ne: \"\"\nn: \"42\"\ns: \"a,b\"\nt: \"true\"\n",
		`{"q":"say \"hi\"\n","my key":"plain text","z":null}`:       "\"my key\": plain text\nq: \"say \\\"hi\\\"\\n\"\nz: null\n",
		`{"m":[[1,2],{"k":"v"},"s"]}`:                               "m[3]:\n  - [2]: 1,2\n  - k: v\n  - s\n",
	}
	// Each input must encode to exactly the expected document.
	for input, want := range cases {
		got, err := encodeTOON(json.RawMessage(input))
		// Encoding valid JSON never fails.
		if err != nil || got != want {
			t.Errorf("encodeTOON(%s)\n got: %q\nwant: %q (%v)", input, got, want, err)
		}
	}
}

// TestHumanRendering checks tables, aligned fields, hidden empties and terminal escaping.
func TestHumanRendering(t *testing.T) {
	list, _ := renderHuman(json.RawMessage(`[{"name":"web","status":"running","url":"https://web.example.com"},{"name":"api","status":"stopped"}]`), false)
	want := "NAME  STATUS   URL\n----  -------  -----------------------\nweb   running  https://web.example.com\napi   stopped  -\n"
	// Uniform records print as an aligned table with header underline and identifying columns first.
	if list != want {
		t.Fatalf("table\n got: %q\nwant: %q", list, want)
	}
	object, _ := renderHuman(json.RawMessage(`{"imageDigest":"sha256:abc","name":"web","secrets":[],"replicas":2,"limits":{"cpu":"0.5"}}`), false)
	want = "Name:          web\nImage digest:  sha256:abc\nReplicas:      2\nLimits:\n  CPU:  0.5\n"
	// Fields are labelled and aligned; empty lists are hidden.
	if object != want {
		t.Fatalf("object\n got: %q\nwant: %q", object, want)
	}
	review, _ := renderHuman(json.RawMessage(`{"name":"evil\u001b[2Jname\u202e","secrets":[]}`), true)
	// Complete reviews keep empty fields, and control or bidi characters are made visible.
	if !strings.Contains(review, `evil\u001b[2Jname\u202e`) || !strings.Contains(review, "Secrets:  None") || strings.ContainsRune(review, 0x1b) {
		t.Fatalf("unsafe or incomplete review: %q", review)
	}
	empty, _ := renderHuman(json.RawMessage(`{}`), false)
	// Empty results still confirm completion.
	if empty != "Done.\n" {
		t.Fatalf("empty result: %q", empty)
	}
}

// TestHumanServerAndKeyListings verifies clear separation, preserved identifiers, sparse columns, and timestamps.
func TestHumanServerAndKeyListings(t *testing.T) {
	assertServerListHuman(t)
	assertSecretAndKeyListingsHuman(t)
	assertPresetAndHostListingsHuman(t)
}

// assertServerListHuman checks hostlier server list cards, blank-line boundaries, and SSH table rendering.
func assertServerListHuman(t *testing.T) {
	t.Helper()
	raw := `{
		"current": "prod-eu",
		"currentHost": "worker-1",
		"servers": {
			"prod-eu": {"url": "https://prod.example.com", "clientId": "cli_1", "enrollment": {"method": "browser-passkey", "email": "ops@example.com"}},
			"staging-us": {"url": "https://staging.example.com", "clientId": "cli_2", "enrollment": {"method": "browser-passkey", "email": "ops@example.com"}}
		},
		"ssh": {
			"prod-eu": {"destination": "ubuntu@10.0.0.1", "port": 22, "managed": true}
		}
	}`
	got, err := renderHuman(json.RawMessage(raw), false)
	// Server profile listing must render cleanly without errors.
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("server list:\n%s", got)
	// Exact profile names, current highlight, blank-line separation, and counted SSH table must appear.
	for _, want := range []string{"\nServers (2)\n", "  [prod-eu] (current)\n", "\n\n  [staging-us]\n", "\nSSH (1)\n", "NAME     DESTINATION      MANAGED  PORT\n"} {
		// Verify each structural boundary is present.
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in server list:\n%s", want, got)
		}
	}
}

// assertSecretAndKeyListingsHuman checks sparse secret columns and separated authorization key cards.
func assertSecretAndKeyListingsHuman(t *testing.T) {
	t.Helper()
	secretsRaw := `{"secrets":[
		{"name":"OPENAI_API_KEY","revision":"e39d660640870fbf02c3a9db7d84409c12dd57a464d1559ae7cd26e6f7cea33a","owner":"chatbot"},
		{"name":"DATABASE_URL","revision":"9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08","swarm":"prod"},
		{"name":"GLOBAL_TOKEN","revision":"4b227777d4dd1fc61c6f884f48641d02b4d121d3fd328cb08b5531fcacdabf8a"}
	]}`
	secretsOut, err := renderHuman(json.RawMessage(secretsRaw), false)
	// Secret listing must keep sparse owner and swarm columns instead of dropping them.
	if err != nil || !strings.Contains(secretsOut, "Secrets (3)\n") || !strings.Contains(secretsOut, "OWNER") || !strings.Contains(secretsOut, "SWARM") {
		t.Fatalf("secret list missing sparse columns: err=%v\n%s", err, secretsOut)
	}
	t.Logf("secret list:\n%s", secretsOut)

	authRaw := `{"authorizations":{
		"auth_9f86":{"id":"auth_9f86","device":"key_1","host":"local","preset":"app-deployer","scope":"actions","apps":["web"],"actions":["apps.deploy"],"expiresAt":1796221785668,"maxUses":100,"uses":3,"revoked":false},
		"auth_4b22":{"id":"auth_4b22","device":"key_2","host":"local","preset":"read-only","scope":"actions","expiresAt":1796221785668,"maxUses":50,"uses":0,"revoked":false}
	}}`
	authOut, err := renderHuman(json.RawMessage(authRaw), false)
	// Authorizations must preserve exact IDs, separate cards with blank lines, and format timestamps.
	if err != nil || !strings.Contains(authOut, "Authorizations (2)\n") || !strings.Contains(authOut, "  [auth_4b22]\n") || !strings.Contains(authOut, "\n\n  [auth_9f86]\n") || !strings.Contains(authOut, "2026-12-02 14:29:45 UTC") {
		t.Fatalf("authorizations list formatting broken: err=%v\n%s", err, authOut)
	}
	t.Logf("authorizations list:\n%s", authOut)
}

// assertPresetAndHostListingsHuman checks host map tables, exact preset keys, and expanded long string lists.
func assertPresetAndHostListingsHuman(t *testing.T) {
	t.Helper()
	hostsRaw := `{"hosts":{"worker-1":{"name":"worker-1","url":"https://w1.example.com:7464","fingerprint":"SHA256:aaa"},"worker-2":{"name":"worker-2","url":"https://w2.example.com:7464","fingerprint":"SHA256:bbb"}}}`
	hostsOut, err := renderHuman(json.RawMessage(hostsRaw), false)
	// Flat host maps must render as an aligned table without mangling hostnames.
	if err != nil || !strings.Contains(hostsOut, "Hosts (2)\n") || !strings.Contains(hostsOut, "worker-1") || !strings.Contains(hostsOut, "NAME") {
		t.Fatalf("hosts list not tabular: err=%v\n%s", err, hostsOut)
	}
	t.Logf("hosts list:\n%s", hostsOut)

	presetsRaw := `{"presets":{"app-deployer":["apps.deploy","apps.rollback","apps.scale","apps.start","apps.stop"],"read-only":["apps.view"]},"permissions":["a","b","c","d","e"]}`
	presetsOut, err := renderHuman(json.RawMessage(presetsRaw), false)
	// Identifier maps must preserve exact hyphenated names even when expanding long lists.
	if err != nil || !strings.Contains(presetsOut, "  app-deployer (5)\n") || !strings.Contains(presetsOut, "  read-only:") || !strings.Contains(presetsOut, "Permissions (5)\n") {
		t.Fatalf("presets list mangled identifiers or list: err=%v\n%s", err, presetsOut)
	}
	assertWideClientTableFitsTerminal(t)
}

// assertWideClientTableFitsTerminal ensures wide client/key tables stay within maxTableWidth without wrapping.
func assertWideClientTableFitsTerminal(t *testing.T) {
	t.Helper()
	raw := `{"clients":[
		{"id":"cli_0123456789abcdef0123456789abcdef","name":"macbook-pro","type":"cli","revoked":false,"deploymentGrant":"auth_0123456789abcdef0123456789abcdef","publicKey":"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMockKeyDataThatIsVeryLongForTesting1234567890"}
	]}`
	got, err := renderHuman(json.RawMessage(raw), false)
	// Wide client tables must render cleanly without exceeding the terminal line width budget.
	if err != nil {
		t.Fatal(err)
	}
	// Check every output line fits cleanly inside maxTableWidth.
	for _, line := range strings.Split(strings.TrimRight(got, "\n"), "\n") {
		// Reject table lines that would wrap into unreadable output on standard terminals.
		if len([]rune(line)) > maxTableWidth {
			t.Fatalf("table line exceeded %d chars (%d): %q", maxTableWidth, len([]rune(line)), line)
		}
	}
}

// TestOperationAndProgressText checks the human operation summary and progress lines.
func TestOperationAndProgressText(t *testing.T) {
	var out bytes.Buffer
	s := &session{out: &out, format: formatHuman}
	operation := map[string]any{"id": "op-1", "kind": "deploy", "name": "hello", "status": "succeeded", "spec": map[string]any{"image": "nginx", "route": "https://hello.example.com"}, "fingerprint": "abc"}
	// Printing a terminal operation must succeed.
	if err := s.printOperation(operation); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	// The headline leads and the bulky spec stays out of the human summary.
	if !strings.HasPrefix(text, "Deploy hello: succeeded\n") || strings.Contains(text, "nginx") || strings.Contains(text, "abc") || !strings.Contains(text, "https://hello.example.com") {
		t.Fatalf("operation summary: %q", text)
	}
	lines := map[string]client.OperationEvent{
		"warning: disk low": {Event: "log", Data: json.RawMessage(`{"level":"warn","message":"disk low"}`)},
		"  pulling\\n":      {Event: "log", Data: json.RawMessage(`{"level":"info","message":"pulling\n"}`)},
	}
	// Each event becomes one escaped line.
	for want, event := range lines {
		// Progress text must match exactly.
		if got := progressLine(event); got != want {
			t.Errorf("progressLine = %q, want %q", got, want)
		}
	}
}

// TestOutputFormatSelection keeps JSON for pipes, honours explicit flags and rejects conflicts.
func TestOutputFormatSelection(t *testing.T) {
	var buffer bytes.Buffer
	// Captured output keeps the original JSON contract.
	if outputFormat(map[string]string{}, &buffer) != formatJSON {
		t.Fatal("piped output is no longer JSON")
	}
	// Explicit flags select their format regardless of the stream.
	if outputFormat(map[string]string{"toon": "true"}, &buffer) != formatTOON || outputFormat(map[string]string{"json": "true"}, &buffer) != formatJSON {
		t.Fatal("explicit format ignored")
	}
	err := RunWithOptions(context.Background(), []string{"status", "--json", "--toon"}, strings.NewReader(""), &buffer, &buffer, Options{Home: t.TempDir()})
	problem, ok := err.(*model.Error)
	// Conflicting flags fail before any connection attempt.
	if !ok || problem.Code != "ARGUMENTS" {
		t.Fatal("conflicting formats accepted", err)
	}
}
