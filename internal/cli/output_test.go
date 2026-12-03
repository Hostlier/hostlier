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

// TestHumanRendering checks tables, aligned fields, spacing, hidden empties and terminal escaping.
func TestHumanRendering(t *testing.T) {
	list, _ := renderHuman(json.RawMessage(`[{"name":"web","status":"running","url":"https://web.example.com"},{"name":"api","status":"stopped"}]`), false)
	want := "NAME   STATUS    URL\n----   -------   -----------------------\nweb    running   https://web.example.com\napi    stopped   -\n"
	// Uniform records print as an aligned table with 3-space gutters and header underline.
	if list != want {
		t.Fatalf("table\n got: %q\nwant: %q", list, want)
	}
	object, _ := renderHuman(json.RawMessage(`{"imageDigest":"sha256:abc","name":"web","secrets":[],"replicas":2,"limits":{"cpu":"0.5"}}`), false)
	want = "Name:          web\nImage digest:  sha256:abc\nReplicas:      2\n\nLimits:\n  CPU:  0.5\n"
	// Fields are labelled and aligned with a clean gap before nested sections; empty lists are hidden.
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

// TestHumanResponsiveListings verifies viewport-responsive tables, narrow card fallbacks, and spacing.
func TestHumanResponsiveListings(t *testing.T) {
	assertResponsiveServerList(t)
	assertResponsiveSecretsAndClients(t)
	assertAuthorizationsAndApps(t)
	assertTerminalWidthEnv(t)
}

// assertResponsiveServerList checks that server profiles render as a table on wide screens and cards on narrow panes.
func assertResponsiveServerList(t *testing.T) {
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
	wide, err := renderHumanWithWidth(json.RawMessage(raw), false, 120)
	// Wide terminal must flatten shallow enrollment into a spacious aligned table with double-gap between sections.
	if err != nil || !strings.Contains(wide, "Servers (2)\n\n  NAME") || !strings.Contains(wide, "prod-eu (current)") || !strings.Contains(wide, "\n\n\nSSH (1)\n\n  NAME") {
		t.Fatalf("wide server list unexpected: err=%v\n%s", err, wide)
	}
	assertMaxLineWidth(t, "wide server list", wide, 120)
	t.Logf("server list (120 cols):\n%s", wide)

	narrow, err := renderHumanWithWidth(json.RawMessage(raw), false, 60)
	// Narrow terminal must automatically switch Servers to underlined vertical cards with blank-line separation.
	if err != nil || !strings.Contains(narrow, "  [prod-eu] (current)\n  -------------------\n") || !strings.Contains(narrow, "\n\n  [staging-us]\n  ------------\n") {
		t.Fatalf("narrow server list did not switch to cards: err=%v\n%s", err, narrow)
	}
	t.Logf("server list (60 cols):\n%s", narrow)
}

// assertResponsiveSecretsAndClients checks wide untruncated revisions, sparse columns, and narrow client cards.
func assertResponsiveSecretsAndClients(t *testing.T) {
	t.Helper()
	rev := "e39d660640870fbf02c3a9db7d84409c12dd57a464d1559ae7cd26e6f7cea33a"
	secretsRaw := `{"secrets":[
		{"name":"OPENAI_API_KEY","revision":"` + rev + `","owner":"chatbot"},
		{"name":"DATABASE_URL","revision":"9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08","swarm":"prod"},
		{"name":"GLOBAL_TOKEN","revision":"4b227777d4dd1fc61c6f884f48641d02b4d121d3fd328cb08b5531fcacdabf8a"}
	]}`
	wideSecrets, err := renderHumanWithWidth(json.RawMessage(secretsRaw), false, 160)
	// Wide terminal must keep sparse owner/swarm columns and display the full 64-char revision without truncation.
	if err != nil || !strings.Contains(wideSecrets, "OWNER") || !strings.Contains(wideSecrets, "SWARM") || !strings.Contains(wideSecrets, rev) {
		t.Fatalf("wide secret list missing full revision or sparse columns: err=%v\n%s", err, wideSecrets)
	}
	t.Logf("secret list (160 cols):\n%s", wideSecrets)

	clientsRaw := `{"clients":[
		{"id":"cli_0123456789abcdef0123456789abcdef","name":"macbook-pro","type":"cli","revoked":false,"deploymentGrant":"auth_0123456789abcdef0123456789abcdef","publicKey":"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMockKeyData1234567890"}
	]}`
	wideClients, err := renderHumanWithWidth(json.RawMessage(clientsRaw), false, 130)
	// Standard/wide clients table must fit cleanly inside the active viewport without wrapping.
	if err != nil || !strings.Contains(wideClients, "NAME") {
		t.Fatalf("wide clients list unexpected: err=%v\n%s", err, wideClients)
	}
	assertMaxLineWidth(t, "wide clients list", wideClients, 130)
	narrowClients, err := renderHumanWithWidth(json.RawMessage(clientsRaw), false, 70)
	// Narrow terminal must switch clients to full-value vertical cards so keys are never crushed.
	if err != nil || !strings.Contains(narrowClients, "  [macbook-pro]\n  -------------\n") || !strings.Contains(narrowClients, "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMockKeyData1234567890") {
		t.Fatalf("narrow clients list did not fall back to full cards: err=%v\n%s", err, narrowClients)
	}
	t.Logf("clients list (70 cols):\n%s", narrowClients)
}

// assertAuthorizationsAndApps checks underlined authorization cards and concise narrow summary cards for apps.
func assertAuthorizationsAndApps(t *testing.T) {
	t.Helper()
	authRaw := `{"authorizations":{
		"auth_9f86":{"id":"auth_9f86","device":"key_1","host":"local","preset":"app-deployer","scope":"actions","apps":["web"],"actions":["apps.deploy"],"expiresAt":1796221785668,"maxUses":100,"uses":3,"revoked":false},
		"auth_4b22":{"id":"auth_4b22","device":"key_2","host":"local","preset":"read-only","scope":"actions","expiresAt":1796221785668,"maxUses":50,"uses":0,"revoked":false}
	}}`
	authOut, err := renderHumanWithWidth(json.RawMessage(authRaw), false, 100)
	// Multi-field authorizations must render as underlined cards with blank lines and UTC timestamps.
	if err != nil || !strings.Contains(authOut, "  [auth_4b22]\n  -----------\n") || !strings.Contains(authOut, "\n\n  [auth_9f86]\n  -----------\n") || !strings.Contains(authOut, "2026-12-02 14:29:45 UTC") {
		t.Fatalf("authorizations formatting unexpected: err=%v\n%s", err, authOut)
	}
	t.Logf("authorizations list (100 cols):\n%s", authOut)

	appsRaw := `{"applications":[
		{"name":"billing-api","status":"running","url":"https://billing.example.com","revision":"rev-1","runtimeId":"rt-1","swarmId":"prod","spec":{"kind":"service","image":"very-long-nested-spec"},"revisions":[{"id":"old-rev"}]}
	]}`
	narrowApps, err := renderHumanWithWidth(json.RawMessage(appsRaw), false, 50)
	// Narrow app listings must emit concise summary cards without dumping bulky nested specs or revisions.
	if err != nil || !strings.Contains(narrowApps, "  [billing-api]\n  -------------\n") || strings.Contains(narrowApps, "very-long-nested-spec") || strings.Contains(narrowApps, "old-rev") {
		t.Fatalf("narrow app list leaked nested spec or broke summary cards: err=%v\n%s", err, narrowApps)
	}
	t.Logf("applications list (50 cols):\n%s", narrowApps)
}

// assertTerminalWidthEnv verifies COLUMNS overrides defaultTerminalWidth for non-TTY writers.
func assertTerminalWidthEnv(t *testing.T) {
	t.Helper()
	t.Setenv("COLUMNS", "144")
	var buf bytes.Buffer
	// Positive COLUMNS values must configure responsive width automatically.
	if got := terminalWidth(&buf); got != 144 {
		t.Fatalf("terminalWidth with COLUMNS=144 got %d, want 144", got)
	}
	t.Setenv("COLUMNS", "")
	// Unset COLUMNS falls back cleanly to defaultTerminalWidth.
	if got := terminalWidth(&buf); got != defaultTerminalWidth {
		t.Fatalf("terminalWidth default got %d, want %d", got, defaultTerminalWidth)
	}
}

// assertMaxLineWidth fails if any rendered line exceeds limit runes.
func assertMaxLineWidth(t *testing.T, label, text string, limit int) {
	t.Helper()
	// Inspect every output line for terminal overflow.
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		// Reject lines that exceed the requested terminal column budget.
		if len([]rune(line)) > limit {
			t.Fatalf("%s exceeded %d cols (%d): %q", label, limit, len([]rune(line)), line)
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
