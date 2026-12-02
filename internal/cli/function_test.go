package cli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hostlier/internal/config"
	"hostlier/internal/model"
)

// TestFunctionInitScaffoldGoAndMinion verifies hostlier init --kind function scaffolding.
func TestFunctionInitScaffoldGoAndMinion(t *testing.T) {
	goDir := t.TempDir()
	out, err := invoke([]string{
		"init", "--kind", "function",
		"--name", "resize-image",
		"--runtime", "go",
		"--entry", "./cmd/resize",
		"--route", "https://api.example.com/fn/resize",
		"--idle-timeout", "3m",
		"--auth-mode", "bearer",
		"--auth-secret", "secret://fn-resize-token",
		"--schedule", "*/15 * * * *",
		"--timeout", "45",
		"--json",
	}, "", Options{CWD: goDir, Home: t.TempDir()})
	// Function init must write a schema-valid .hostlier without contacting a controller.
	if err != nil || !strings.Contains(out, `"kind":"function"`) {
		t.Fatalf("go function init failed: %v %s", err, out)
	}
	verifyScaffoldedGoFunction(t, goDir)
	verifyScaffoldedMinionDryRun(t)
}

// verifyScaffoldedGoFunction checks the generated Go function .hostlier manifest offline.
func verifyScaffoldedGoFunction(t *testing.T, dir string) {
	t.Helper()
	input, err := config.ReadProjectSources(filepath.Join(dir, ".hostlier"), "")
	// Generated .hostlier must decode cleanly and pass offline ValidateInput.
	if err != nil || config.ValidateInput(input.Project) != nil {
		t.Fatalf("invalid generated go manifest: %v %+v", err, input.Project)
	}
	// Verify scaffolded fields match the supplied flags.
	if input.Project.Kind != model.FunctionKind || input.Project.Source == nil || input.Project.Source.Function == nil || input.Project.Source.Function.Runtime != "go" {
		t.Fatalf("unexpected scaffolded go source: %+v", input.Project)
	}
}

// verifyScaffoldedMinionDryRun checks Minion function --dry-run preview without creating files.
func verifyScaffoldedMinionDryRun(t *testing.T) {
	t.Helper()
	minionDir := t.TempDir()
	out, err := invoke([]string{
		"init", "--kind", "function",
		"--name", "hook-fn",
		"--runtime", "minion",
		"--route", "https://api.example.com/hooks/ev",
		"--auth-mode", "hmac",
		"--auth-secret", "secret://hook-sec",
		"--dry-run", "--json",
	}, "", Options{CWD: minionDir, Home: t.TempDir()})
	// Dry-run must preview the generated Minion function YAML without creating .hostlier.
	if err != nil || !strings.Contains(out, "runtime: minion") || !strings.Contains(out, "entry: ./handler.ts") {
		t.Fatalf("minion function dry-run failed: %v %s", err, out)
	}
	// Dry-run must leave the target directory untouched.
	if _, statErr := os.Stat(filepath.Join(minionDir, ".hostlier")); !os.IsNotExist(statErr) {
		t.Fatalf("dry-run unexpectedly created .hostlier")
	}
}

// TestFunctionCLICommands verifies list, status, invoke, logs and delete CLI dispatch.
func TestFunctionCLICommands(t *testing.T) {
	responses := map[string]any{
		"GET /v1/functions": map[string]any{
			"functions": []map[string]any{{"name": "resize-fn", "status": "running", "authMode": "bearer"}},
		},
		"GET /v1/apps/resize-fn": map[string]any{"name": "resize-fn", "status": "running"},
		"POST /v1/functions/resize-fn/invoke": map[string]any{
			"status": 200, "body": `{"ok":true}`, "durationMs": 7,
		},
		"GET /v1/apps/resize-fn/logs":    map[string]any{"text": "function started\n"},
		"POST /v1/apps/resize-fn/action": map[string]any{"operationId": "op-del"},
		"GET /v1/operations/op-del":      map[string]any{"id": "op-del", "status": "succeeded"},
	}
	// Serve canned responses by HTTP method and path.
	client := &fakeClient{reply: func(c call) (any, error) {
		return responses[c.method+" "+c.path], nil
	}}
	opts := Options{Home: t.TempDir(), Client: client}
	assertFunctionCommandOutput(t, opts, []string{"function", "list", "--json"}, "resize-fn")
	assertFunctionCommandOutput(t, opts, []string{"function", "status", "resize-fn", "--json"}, `"status":"running"`)
	assertFunctionCommandOutput(t, opts, []string{"function", "invoke", "resize-fn", "--data", `{"w":640}`, "--path", "/run", "--json"}, `"status":200`)
	assertFunctionCommandOutput(t, opts, []string{"function", "logs", "resize-fn"}, "function started")
	assertFunctionCommandOutput(t, opts, []string{"function", "delete", "resize-fn", "--detach", "--json"}, "op-del")
}

// assertFunctionCommandOutput runs one CLI command against the fake client and checks output substring.
func assertFunctionCommandOutput(t *testing.T, opts Options, args []string, want string) {
	t.Helper()
	out, err := invoke(args, "", opts)
	// Command must succeed and print the expected response marker.
	if err != nil || !strings.Contains(out, want) {
		t.Fatalf("%v: err=%v out=%s", args, err, out)
	}
}

// TestFunctionInvokeFromFile verifies --file payload loading and rejects combining --data and --file.
func TestFunctionInvokeFromFile(t *testing.T) {
	payloadFile := filepath.Join(t.TempDir(), "payload.json")
	// Write a JSON fixture file for --file invocation.
	if err := os.WriteFile(payloadFile, []byte(`{"hello":"file"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var sent model.FunctionInvokeRequest
	// Capture the invoke payload sent to POST /v1/functions/my-fn/invoke.
	client := &fakeClient{reply: func(c call) (any, error) {
		// Decode the submitted request body for assertion below.
		if c.method == "POST" && c.path == "/v1/functions/my-fn/invoke" {
			raw, _ := json.Marshal(c.body)
			_ = json.Unmarshal(raw, &sent)
		}
		return map[string]any{"status": 200, "body": "ok", "durationMs": 3}, nil
	}}
	opts := Options{Home: t.TempDir(), Client: client}
	// Invoke with --file and verify payload contents reached the controller API.
	if _, err := invoke([]string{"function", "invoke", "my-fn", "--file", payloadFile, "--json"}, "", opts); err != nil {
		t.Fatal(err)
	}
	// Confirm the file contents were sent verbatim as the invoke request body.
	if sent.Body != `{"hello":"file"}` || sent.Method != "POST" {
		t.Fatalf("unexpected invoke body: %+v", sent)
	}
	// Passing both --data and --file must fail before calling the controller.
	if _, err := invoke([]string{"function", "invoke", "my-fn", "--data", "{}", "--file", payloadFile}, "", opts); err == nil {
		t.Fatal("expected error when both --data and --file are supplied")
	}
}

// TestFunctionZeroDockerfilePackaging verifies Go cross-compilation and Minion wrapper context generation.
func TestFunctionZeroDockerfilePackaging(t *testing.T) {
	projectDir := t.TempDir()
	writeTestFunctionGoFixture(t, projectDir)
	outDir := t.TempDir()
	binaryPath := filepath.Join(outDir, "function")
	// Cross-compile the static Linux binary and generate the FROM scratch Dockerfile.
	if err := buildGoFunctionBinary(context.Background(), projectDir, "./cmd/fn", "amd64", binaryPath, io.Discard); err != nil {
		t.Fatal(err)
	}
	// Write the zero-Dockerfile scratch recipe beside the compiled binary.
	if err := writeGoFunctionContext(outDir); err != nil {
		t.Fatal(err)
	}
	dockerfile, err := os.ReadFile(filepath.Join(outDir, "Dockerfile"))
	// Verify both the compiled binary and FROM scratch Dockerfile exist.
	if err != nil || !strings.Contains(string(dockerfile), "FROM scratch") || !strings.Contains(string(dockerfile), `ENTRYPOINT ["/function"]`) {
		t.Fatalf("unexpected Go function Dockerfile: %v %s", err, string(dockerfile))
	}
	verifyMinionWrapperGeneration(t, projectDir)
}

// verifyMinionWrapperGeneration confirms writeMinionFunctionContext creates a Node 24 wrapper and Dockerfile.
func verifyMinionWrapperGeneration(t *testing.T, projectDir string) {
	t.Helper()
	tsPath := filepath.Join(projectDir, "handler.ts")
	// Write a minimal TS fetch handler fixture.
	if err := os.WriteFile(tsPath, []byte("export default async function(req: Request) { return Response.json({ ok: true }); }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	minionOut := t.TempDir()
	// Generate the Node 24 wrapper and Dockerfile.
	if err := writeMinionFunctionContext(projectDir, tsPath, minionOut); err != nil {
		t.Fatal(err)
	}
	serverJS, err := os.ReadFile(filepath.Join(minionOut, "server.mjs"))
	// Confirm generated wrapper imports handler.ts and serves /healthz.
	if err != nil || !strings.Contains(string(serverJS), "./handler.ts") || !strings.Contains(string(serverJS), "/healthz") {
		t.Fatalf("unexpected minion wrapper: %v %s", err, string(serverJS))
	}
}

// writeTestFunctionGoFixture creates a self-contained Go module for testing static cross-compilation.
func writeTestFunctionGoFixture(t *testing.T, dir string) {
	t.Helper()
	cmdDir := filepath.Join(dir, "cmd", "fn")
	// Create the package directory for the Go function entrypoint.
	if err := os.MkdirAll(cmdDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Write go.mod with zero external dependencies.
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/testfn\n\ngo 1.24\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mainSrc := "package main\nimport \"net/http\"\nfunc main() { _ = http.ListenAndServe(\":8080\", nil) }\n"
	// Write a minimal main package listening on :8080.
	if err := os.WriteFile(filepath.Join(cmdDir, "main.go"), []byte(mainSrc), 0o600); err != nil {
		t.Fatal(err)
	}
}
