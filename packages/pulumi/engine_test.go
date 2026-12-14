package pulumi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"hostlier/packages/iac"
	"hostlier/pkg/packagekit"
	"hostlier/pkg/packagekit/protected"
	"hostlier/pkg/workflow"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fixture contains actual prebuilt native programs, provider and backend paths.
type fixture struct {
	handler   packagekit.Handler
	request   workflow.Request
	installed iac.Installed
	directory string
}

// fixtureProgram writes only under a unique local integration-test directory.
const fixtureProgram = "name: hostlier-local\nruntime:\n  name: go\n  options:\n    binary: ./app\n"

// newFixture requires explicitly prepared pinned runtime files and performs no downloads.
func newFixture(t *testing.T) fixture {
	t.Helper()
	cliDir := os.Getenv("HOSTLIER_PULUMI_TEST_CLI_DIR")
	program := os.Getenv("HOSTLIER_PULUMI_TEST_PROGRAM")
	provider := os.Getenv("HOSTLIER_PULUMI_TEST_PROVIDER")
	if cliDir == "" || program == "" || provider == "" {
		t.Skip("prepare pinned Pulumi CLI, program and provider; see docs/optional-iac-packages.md")
	}
	root, err := os.MkdirTemp("", "hostlier-pulumi-fixture-")
	if err != nil {
		t.Fatal(err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	bundleRoot := filepath.Join(root, "bundle")
	os.MkdirAll(filepath.Join(bundleRoot, "program"), 0700)
	os.MkdirAll(filepath.Join(bundleRoot, "home", "plugins", "resource-local-v0.0.1"), 0700)
	copyFixture(t, filepath.Join(cliDir, "pulumi"), filepath.Join(bundleRoot, "pulumi"))
	copyFixture(t, filepath.Join(cliDir, "pulumi-language-go"), filepath.Join(bundleRoot, "pulumi-language-go"))
	copyFixture(t, program, filepath.Join(bundleRoot, "program", "app"))
	installGoDiscovery(t, bundleRoot)

	copyFixture(t, provider, filepath.Join(bundleRoot, "home", "plugins", "resource-local-v0.0.1", "pulumi-resource-local"))
	os.WriteFile(filepath.Join(bundleRoot, "program", "Pulumi.yaml"), []byte(fixtureProgram), 0600)
	b := fixtureManifest(t, bundleRoot)
	installed := iac.Installed{Bundle: b, Outputs: []string{"value", "private"}, SecretEnvironment: map[string]string{"backend": "PULUMI_CONFIG_PASSPHRASE"}}
	handler, err := New(map[string]iac.Installed{"fixture": installed})
	if err != nil {
		t.Fatal(err)
	}
	req := workflow.Request{Version: 1, Action: "plan", Key: "namespace/app/infrastructure", Step: workflow.Step{ID: "infrastructure", Package: "pulumi", Config: map[string]any{"bundle": "fixture", "variables": map[string]string{"value": "first", "second": "stable", "directory": root}}}, Secrets: map[string]string{"backend": "test-backend-passphrase"}, Host: &workflow.HostContext{StateDir: filepath.Join(root, "state")}}
	return fixture{handler: handler, request: req, installed: installed, directory: root}
}

// copyFixture preserves owner execute permissions for prebuilt administrator-installed binaries.
func copyFixture(t *testing.T, source, target string) {
	t.Helper()
	raw, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(target, raw, 0700); err != nil {
		t.Fatal(err)
	}
}

// planApply executes a real saved update plan and returns the resulting private receipt.
func planApply(t *testing.T, f fixture, r workflow.Request) workflow.Response {
	t.Helper()
	r.Action = "plan"
	r.Prepared = nil
	planned, err := f.handler.Handle(context.Background(), r)
	if err != nil {
		t.Fatal("real constrained preview", err)
	}
	r.Action = "apply"
	r.Prepared = planned.Prepared.Payload
	result, err := f.handler.Handle(context.Background(), r)
	if err != nil {
		t.Fatal("real constrained update", err)
	}
	r.Action = "inspect"
	observed, err := f.handler.Handle(context.Background(), r)
	if err != nil || observed.Inspection.Status != workflow.Completed {
		t.Fatal("receipt inspection", err)
	}
	r.Action = "apply"
	if _, err = f.handler.Handle(context.Background(), r); err == nil {
		t.Fatal("blind replay accepted")
	}
	return result
}

// TestRealPulumiConstrainedPlan exercises genuine file-provider CRUD with no cloud service.
func TestRealPulumiConstrainedPlan(t *testing.T) {
	f := newFixture(t)
	result := planApply(t, f, f.request)
	if result.Result.Outputs["value"] != "first" || result.Result.PrivateOutputs["private"] != "sentinel-private-output" {
		t.Fatal("sensitive output classification")
	}
	assertFile(t, filepath.Join(f.directory, "first.txt"), "first")
	r := f.request
	r.Previous = result.Result.State
	r.Step.Config["variables"].(map[string]string)["value"] = "second"
	result = planApply(t, f, r)
	assertFile(t, filepath.Join(f.directory, "first.txt"), "second")
	r.Previous = result.Result.State
	planApply(t, f, r)
}

// assertFile verifies actual provider-side mutation rather than component-only engine metadata.
func assertFile(t *testing.T, path, want string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != want {
		t.Fatal("provider file mutation", err)
	}
}

// installGoDiscovery pins the actual Go binary and minimal metadata used by the language host.
func installGoDiscovery(t *testing.T, root string) {
	t.Helper()
	goCLI, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	copyFixture(t, goCLI, filepath.Join(root, "go"))
	metadata := filepath.Join(root, "goroot")
	if err = os.MkdirAll(filepath.Join(metadata, "pkg"), 0700); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(goCLI, "env", "GOROOT")
	raw, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	version, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(raw)), "VERSION"))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(metadata, "VERSION"), version, 0600); err != nil {
		t.Fatal(err)
	}
}

// directExecution isolates the native semantic test from the package's request identity guard.
// Production protocol calls reject this deliberate configuration mismatch before native execution.
func directExecution(t *testing.T, f fixture) iac.Execution {
	t.Helper()
	backends, err := filepath.Glob(filepath.Join(f.request.Host.StateDir, "iac-pulumi", "owner-*"))
	if err != nil || len(backends) != 1 {
		t.Fatal("native backend identity", err)
	}
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(work, 0700); err != nil {
		t.Fatal(err)
	}
	if err = f.installed.Bundle.Materialize(work); err != nil {
		t.Fatal(err)
	}
	return iac.Execution{Installed: f.installed, Workspace: work, Backend: backends[0], Owner: f.request.Key, Operation: "native-constraint-fixture", Variables: map[string]string{"directory": f.directory, "value": "approved", "second": "stable"}, Environment: map[string]string{"PULUMI_CONFIG_PASSPHRASE": "test-backend-passphrase"}}
}

// TestRealPulumiIncrementalConstraintFailure proves that saved-plan enforcement can follow earlier effects.
func TestRealPulumiIncrementalConstraintFailure(t *testing.T) {
	f := newFixture(t)
	planApply(t, f, f.request)
	e := directExecution(t, f)
	saved, _, err := (Engine{}).Plan(context.Background(), e)
	if err != nil {
		t.Fatal("native saved update plan", err)
	}
	e.Variables["second"] = "unapproved-extra-update"
	if err = (Engine{}).Apply(context.Background(), e, saved); err == nil {
		t.Fatal("native constraint accepted extra mutation")
	}
	assertFile(t, filepath.Join(f.directory, "first.txt"), "approved")
	assertFile(t, filepath.Join(f.directory, "second.txt"), "stable")
}

// fixtureManifest pins every program, runtime and local provider byte in the installed bundle.
func fixtureManifest(t *testing.T, bundleRoot string) protected.Bundle {
	t.Helper()
	b := protected.Bundle{Root: bundleRoot, Platform: runtime.GOOS + "/" + runtime.GOARCH, Files: map[string]string{}}
	err := filepath.WalkDir(bundleRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		relative, _ := filepath.Rel(bundleRoot, path)
		b.Files[filepath.ToSlash(relative)] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestBuildStackConfigQualifiesProjectAndSeparatesSecrets prevents provider-namespace injection and argv secret leakage.
func TestBuildStackConfigQualifiesProjectAndSeparatesSecrets(t *testing.T) {
	work := t.TempDir()
	if err := os.MkdirAll(filepath.Join(work, "program"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "program", "Pulumi.yaml"), []byte(fixtureProgram), 0600); err != nil {
		t.Fatal(err)
	}
	project, err := projectName(iac.Execution{Workspace: work})
	if err != nil || project != "hostlier-local" {
		t.Fatalf("projectName() = %q, %v", project, err)
	}
	plaintext, secrets, err := buildStackConfig(project, iac.Execution{
		Variables:       map[string]string{"env": "prod", "api_token": "super-secret"},
		SecretVariables: map[string]bool{"api_token": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if plaintext["hostlier-local:env"].Value != "prod" {
		t.Fatalf("expected qualified plaintext key, got %+v", plaintext)
	}
	if _, leaked := plaintext["hostlier-local:api_token"]; leaked {
		t.Fatal("secret variable placed in plaintext ConfigMap")
	}
	if secrets["hostlier-local:api_token"] != "super-secret" {
		t.Fatalf("expected qualified secret key, got %+v", secrets)
	}
	for _, bad := range []string{"aws:region", "pulumi:config", "--secret", "foo.bar", "-flag"} {
		if _, _, err := buildStackConfig(project, iac.Execution{Variables: map[string]string{bad: "val"}}); err == nil {
			t.Fatalf("buildStackConfig accepted unsafe key %q", bad)
		}
	}
}
