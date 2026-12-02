package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"hostlier/internal/model"
)

// workflowBackend constructs the real adapter with no external cluster access.
func workflowBackend(t *testing.T) *K3s {
	t.Helper()
	adapter, err := New(Options{Type: "k3s", StateDir: t.TempDir()})
	// Runtime fixture creation must succeed without contacting a real cluster.
	if err != nil {
		t.Fatal(err)
	}
	return adapter.(*K3s)
}

// workflowExecution supplies valid immutable identities and bounded resources.
func workflowExecution() model.WorkflowExecution {
	return model.WorkflowExecution{ID: strings.Repeat("a", 64), Digest: strings.Repeat("b", 64), CPU: "0.5", Memory: "256Mi", Attempt: 1, TimeoutSeconds: 60}
}

// TestWorkflowPodHasNoPublicOrHostAuthority checks the entire manifest rather than an isolated helper.
func TestWorkflowPodHasNoPublicOrHostAuthority(t *testing.T) {
	k := workflowBackend(t)
	objects := k.workflowManifests(workflowExecution(), "local-node")
	// A workflow may create only its namespace, isolation policy and Job.
	if len(objects) != 3 || objects[0]["kind"] != "Namespace" || objects[1]["kind"] != "NetworkPolicy" || objects[2]["kind"] != "Job" {
		t.Fatal("unexpected workflow resources")
	}
	raw, err := json.Marshal(objects)
	// Inspect the complete rendered pod policy as JSON.
	if err != nil {
		t.Fatal(err)
	}
	assertWorkflowManifest(t, string(raw))
}

// assertWorkflowManifest verifies pod confinement and controller-owned recovery settings.
func assertWorkflowManifest(t *testing.T, raw string) {
	t.Helper()
	// Check the execution limits and isolation controls required by private workflows.
	for _, required := range []string{`"restartPolicy":"Never"`, `"backoffLimit":0`, `"stdinOnce":true`, `"automountServiceAccountToken":false`, `"readOnlyRootFilesystem":true`, `"allowPrivilegeEscalation":false`, `"runAsUser":65532`, `"ingress":[]`, `"cidr":"0.0.0.0/0"`, `"169.254.0.0/16"`, `"activeDeadlineSeconds":60`, `"emptyDir":{"sizeLimit":"256Mi"}`, `"nodeName":"local-node"`, `"imagePullPolicy":"Never"`} {
		// Each required control must be present in the rendered manifest.
		if !strings.Contains(raw, required) {
			t.Errorf("missing %s", required)
		}
	}
	// Check that no external listener, host mount or credential authority is added.
	for _, forbidden := range []string{`"hostPath"`, `"hostNetwork"`, `"hostPID"`, `"containerPort"`, `"hostPort"`, `"kind":"Service"`, `"kind":"Ingress"`, `"persistentVolumeClaim"`, `"secretKeyRef"`, `"privileged":true`} {
		// Reject any unexpected privilege or public routing configuration.
		if strings.Contains(raw, forbidden) {
			t.Errorf("unexpected authority: %s", forbidden)
		}
	}
}

// TestWorkflowCleanupRefusesUnownedNamespaces prevents stale run IDs deleting another owner's resources.
func TestWorkflowCleanupRefusesUnownedNamespaces(t *testing.T) {
	k := workflowBackend(t)
	// Simulate discovering a namespace that the controller does not own.
	k.options.KubeRun = func(ctx context.Context, args []string, input []byte) ([]byte, error) {
		// Ownership rejection must happen before issuing any mutation.
		if !strings.Contains(strings.Join(args, " "), "get namespace") {
			t.Fatal("unowned resource was mutated", args)
		}
		return []byte(`{"metadata":{"labels":{"io.hostlier.managed":"true","io.hostlier.owner":"someone-else"}}}`), nil
	}
	// An unowned namespace must never be deleted during workflow cleanup.
	if err := k.CleanupWorkflow(context.Background(), workflowExecution()); err == nil {
		t.Fatal("unowned namespace deletion accepted")
	}
}

// TestWorkflowCleanupIsIdempotent verifies absence after a lost deletion response is accepted.
func TestWorkflowCleanupIsIdempotent(t *testing.T) {
	k := workflowBackend(t)
	// Simulate a namespace that was already deleted before the response arrived.
	k.options.KubeRun = func(context.Context, []string, []byte) ([]byte, error) { return nil, nil }
	calls := 0
	// Record exact image absence checks without running containerd.
	k.options.WorkflowCommand = func(ctx context.Context, args []string, input io.Reader, output io.Writer) error {
		calls++
		// Cleanup must query only this run's generated image reference.
		if !strings.Contains(strings.Join(args, " "), "images list --quiet name==hostlier.local/workflow-") {
			t.Fatal("unexpected image mutation", args)
		}
		return nil
	}
	// The first cleanup observes already absent resources successfully.
	if err := k.CleanupWorkflow(context.Background(), workflowExecution()); err != nil {
		t.Fatal(err)
	}
	// Repeating cleanup must preserve the same absence result.
	if err := k.CleanupWorkflow(context.Background(), workflowExecution()); err != nil {
		t.Fatal(err)
	}
	// Each retry must independently confirm the image reference is absent.
	if calls != 2 {
		t.Fatal("cleanup did not verify exact image absence")
	}
}

// TestWorkflowScratchImageUsesExactStaticProgram builds a Linux binary and inspects its actual image.
func TestWorkflowScratchImageUsesExactStaticProgram(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "main.go")
	// Build a real executable to test scratch image construction.
	if err := os.WriteFile(source, []byte("package main\nfunc main(){}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "program")
	command := exec.Command("go", "build", "-trimpath", "-o", path, source)
	command.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
	// Cross-compilation failures must be visible before image assertions.
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, output)
	}
	// Match the private recovery pin permissions used by the controller.
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	// Hash the exact compiled artifact used by the image builder.
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)
	run := workflowExecution()
	run.ProgramPath, run.Digest = path, hex.EncodeToString(digest[:])
	assertScratchImage(t, run)
	run.Digest = strings.Repeat("0", 64)
	// A replaced executable must fail the runtime digest check.
	if _, err := workflowImage(run); err == nil {
		t.Fatal("changed executable accepted")
	}
}

// assertScratchImage confirms no downloaded base image or dynamic runtime is required.
func assertScratchImage(t *testing.T, run model.WorkflowExecution) {
	t.Helper()
	image, err := workflowImage(run)
	// Construct a real OCI image from the verified static program.
	if err != nil {
		t.Fatal(err)
	}
	config, err := image.ConfigFile()
	// Read the final OCI configuration after appending its executable layer.
	if err != nil {
		t.Fatal(err)
	}
	// Require the correct platform, non-root identity and single executable entrypoint.
	if config.OS != "linux" || config.Architecture != runtime.GOARCH || config.Config.User != "65532:65532" || strings.Join(config.Config.Entrypoint, " ") != "/workflow" {
		t.Fatal("invalid scratch image configuration", config)
	}
	layers, err := image.Layers()
	// The image must retain its executable layer and use no base image layers.
	if err != nil || len(layers) != 1 {
		t.Fatal("unexpected base image layers", err)
	}
}

// TestWaitWorkflowPodRunningHandlesContainerCreatingAndFailures guards against premature kubectl attach races.
func TestWaitWorkflowPodRunningHandlesContainerCreatingAndFailures(t *testing.T) {
	k := workflowBackend(t)
	polls := 0
	// Simulate ContainerCreating on the first poll and Running on the second poll.
	k.options.KubeRun = func(_ context.Context, args []string, _ []byte) ([]byte, error) {
		polls++
		// Return ContainerCreating first to confirm polling waits until CRI reports Running.
		if polls == 1 {
			return []byte(`{"items":[{"metadata":{"name":"workflow-abc"},"status":{"containerStatuses":[{"name":"workflow","state":{"waiting":{"reason":"ContainerCreating"}}}]}}]}`), nil
		}
		return []byte(`{"items":[{"metadata":{"name":"workflow-abc"},"status":{"containerStatuses":[{"name":"workflow","state":{"running":{"startedAt":"2026-12-02T00:00:00Z"}}}]}}]}`), nil
	}
	podName, err := k.waitWorkflowPodRunning(context.Background(), "hostlier-workflow-ns")
	// Polling must return the exact pod name once container status transitions to running.
	if err != nil || podName != "workflow-abc" || polls != 2 {
		t.Fatalf("got pod=%q err=%v polls=%d", podName, err, polls)
	}
	// Permanent kubelet startup failures must fail immediately instead of waiting for timeout.
	k.options.KubeRun = func(_ context.Context, _ []string, _ []byte) ([]byte, error) {
		return []byte(`{"items":[{"metadata":{"name":"workflow-bad"},"status":{"containerStatuses":[{"name":"workflow","state":{"waiting":{"reason":"ErrImagePull"}}}]}}]}`), nil
	}
	// ErrImagePull must surface an error on the very first probe.
	if _, err := k.waitWorkflowPodRunning(context.Background(), "hostlier-workflow-ns"); err == nil {
		t.Fatal("expected fatal startup failure for ErrImagePull")
	}
}

// TestAttachWorkflowPodWatchdogCancelsSilentAttachAndDisarmsOnOutput verifies stalled legacy attaches abort while active runs continue.
func TestAttachWorkflowPodWatchdogCancelsSilentAttachAndDisarmsOnOutput(t *testing.T) {
	original := workflowAttachHandshakeTimeout
	workflowAttachHandshakeTimeout = 40 * time.Millisecond
	// Restore the default handshake watchdog timeout after this test completes.
	t.Cleanup(func() { workflowAttachHandshakeTimeout = original })

	k := workflowBackend(t)
	// Simulate a stalled attach that never emits a single stdout byte.
	k.options.WorkflowCommand = func(ctx context.Context, _ []string, _ io.Reader, _ io.Writer) error {
		<-ctx.Done()
		return ctx.Err()
	}
	start := time.Now()
	err := k.attachWorkflowPod(context.Background(), "hostlier-workflow-ns", "workflow-silent", strings.NewReader(""), io.Discard)
	// Silent attaches must cancel promptly when the pre-handshake watchdog fires.
	if err == nil || time.Since(start) > time.Second {
		t.Fatalf("expected prompt watchdog cancellation, got err=%v elapsed=%v", err, time.Since(start))
	}

	// Simulate an active attach that writes hello immediately and then executes longer than the watchdog window.
	k.options.WorkflowCommand = func(ctx context.Context, _ []string, _ io.Reader, output io.Writer) error {
		// Emit the initial protocol frame to disarm the pre-handshake watchdog.
		if _, err := output.Write([]byte("{\"kind\":\"hello\"}\n")); err != nil {
			return err
		}
		// Remain active past the handshake deadline to prove long-running workflows are not interrupted.
		select {
		case <-ctx.Done(): // Unexpected watchdog cancellation after stdout became active.
			return ctx.Err()
		case <-time.After(120 * time.Millisecond): // Normal activity execution past the handshake window.
			return nil
		}
	}
	var buf bytes.Buffer
	// Active output must disarm the watchdog and preserve all stdout bytes verbatim.
	if err := k.attachWorkflowPod(context.Background(), "hostlier-workflow-ns", "workflow-active", strings.NewReader(""), &buf); err != nil {
		t.Fatalf("active attach cancelled unexpectedly: %v", err)
	}
	// Forwarded protocol output must remain intact.
	if buf.String() != "{\"kind\":\"hello\"}\n" {
		t.Fatalf("unexpected forwarded stdout: %q", buf.String())
	}
}
