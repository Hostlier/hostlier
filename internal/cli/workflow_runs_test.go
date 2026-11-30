package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"hostlier/internal/workflowrun"
)

// TestWorkflowPlaybackIsOffline verifies no controller profile or executable is consulted.
func TestWorkflowPlaybackIsOffline(t *testing.T) {
	root := t.TempDir()
	event := workflowrun.Event{Version: 1, RunID: strings.Repeat("a", 64), Sequence: 1, Kind: "checkpoint", Data: json.RawMessage(`{"offset":10}`)}
	data, _ := json.Marshal(event)
	path := filepath.Join(root, "history.jsonl")
	// Create a private portable history without any controller profile.
	if err := os.WriteFile(path, append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	err := RunWithOptions(context.Background(), []string{"workflow", "replay", "--file", path, "--json"}, strings.NewReader(""), &output, &bytes.Buffer{}, Options{Home: root, CWD: root})
	// Offline playback must expose the recorded event and checkpoint data.
	if err != nil || !strings.Contains(output.String(), "checkpoint") || !strings.Contains(output.String(), "offset") {
		t.Fatal("offline replay failed", err, output.String())
	}
}

// TestWorkflowSDKInstallationPreservesUserPackages verifies local source installation and ownership checks.
func TestWorkflowSDKInstallationPreservesUserPackages(t *testing.T) {
	root := t.TempDir()
	// Supply an existing module whose import path can be used by the installed SDK.
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/workflows\n\ngo 1.24.0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	err := RunWithOptions(context.Background(), []string{"sdk", "install", "go", "--directory", root, "--json"}, strings.NewReader(""), &output, &bytes.Buffer{}, Options{Home: root, CWD: root})
	// SDK source installation must succeed without controller access.
	if err != nil {
		t.Fatal(err)
	}
	// The advertised import path must match the existing module.
	if !strings.Contains(output.String(), "example.com/workflows/hostlierworkflow") {
		t.Fatal(output.String())
	}
	data, err := os.ReadFile(filepath.Join(root, "hostlierworkflow", "checkpoint.go"))
	// The installed SDK must include its durable checkpoint API.
	if err != nil || !strings.Contains(string(data), "func (c *ActivityContext) Checkpoint") {
		t.Fatal("SDK sources missing", err)
	}
	buildInstalledWorkflowSDK(t, root)
	// Remove installer ownership to model a user-maintained package.
	if err := os.Remove(filepath.Join(root, "hostlierworkflow", ".hostlier-workflow-sdk")); err != nil {
		t.Fatal(err)
	}
	err = RunWithOptions(context.Background(), []string{"sdk", "install", "workflow-go", "--directory", root}, strings.NewReader(""), &output, &bytes.Buffer{}, Options{Home: root, CWD: root})
	// A subsequent installation must preserve the now user-owned directory.
	if err == nil {
		t.Fatal("user-owned package overwritten")
	}
}

// buildInstalledWorkflowSDK proves the copied package needs no imports from Hostlier's internal module.
func buildInstalledWorkflowSDK(t *testing.T, root string) {
	t.Helper()
	source := `package main
import (
 "context"
 "encoding/json"
 "os"
 workflowkit "example.com/workflows/hostlierworkflow"
)
func run(ctx *workflowkit.Context, input json.RawMessage) (any,error) { return input,nil }
func main() {
 p,err := workflowkit.BuildWorkflow(workflowkit.Definition{Name:"example",Version:"v1",Run:run})
 if err != nil { panic(err) }
 if err := p.Serve(context.Background(),os.Stdin,os.Stdout); err != nil { os.Exit(1) }
}
`
	// This is a standalone user module with only the locally installed SDK source.
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("go", "build", "-o", filepath.Join(root, "workflow"), ".")
	command.Dir = root
	command.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOWORK=off", "GOPROXY=off")
	output, err := command.CombinedOutput()
	// Cross-compilation must work without downloading the repository or any SDK dependency.
	if err != nil {
		t.Fatalf("standalone workflow build: %v %s", err, output)
	}
}
