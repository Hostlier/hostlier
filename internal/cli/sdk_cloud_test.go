package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestBundledCloudSDKInstall proves the local command never needs npm, Go module fetching or a controller.
func TestBundledCloudSDKInstall(t *testing.T) {
	project := t.TempDir()
	options := Options{CWD: project, Home: t.TempDir(), InstallSDK: func(_ context.Context, _, _, _ string) error {
		t.Fatal("cloud installation called the Go package installer")
		return nil
	}}
	// The command can be repeated to upgrade an earlier CLI-bundled client.
	for i := 0; i < 2; i++ {
		out, err := invoke([]string{"sdk", "install", "cloud", "--directory", project}, "", options)
		if err != nil || !strings.Contains(out, "@hostlier/cloud-sdk") {
			t.Fatalf("install %d: %v %s", i, err, out)
		}
	}
	dir := filepath.Join(project, "node_modules", "@hostlier", "cloud-sdk")
	for _, name := range cloudSDKFiles {
		if info, err := os.Stat(filepath.Join(dir, name)); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			t.Fatalf("missing bundled %s: %v", name, err)
		}
	}
}

// TestBundledCloudSDKInstallRejectsConflicts preserves an existing package owned by another tool.
func TestBundledCloudSDKInstallRejectsConflicts(t *testing.T) {
	project := t.TempDir()
	scope := filepath.Join(project, "node_modules", "@hostlier")
	if err := os.MkdirAll(scope, 0755); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(scope, "cloud-sdk")
	if err := os.Mkdir(destination, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destination, "package.json"), []byte(`{"name":"@hostlier/cloud-sdk"}`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := invoke([]string{"sdk", "install", "cloud"}, "", Options{CWD: project, Home: t.TempDir()}); err == nil {
		t.Fatal("overwrote a package managed outside Hostlier")
	}
	if _, err := invoke([]string{"sdk", "install", "cloud", "--version", "v1"}, "", Options{CWD: project, Home: t.TempDir()}); err == nil {
		t.Fatal("accepted conflicting Go SDK version")
	}
}

// TestBundledCloudGoSDKInstall copies the Go wrapper and builds the installed sources without fetching dependencies.
func TestBundledCloudGoSDKInstall(t *testing.T) {
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, "go.mod"), []byte("module example.com/backend\n\ngo 1.24.0\n\nrequire connectrpc.com/connect v1.12.0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// Pre-populate a legacy flat bundled layout to verify upgrading removes obsolete files.
	legacyDir := filepath.Join(project, "hostliercloud")
	if err := os.MkdirAll(filepath.Join(legacyDir, "controlrpc"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, ".hostlier-cloud-sdk"), []byte("bundled\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "api.go"), []byte("package cloudsdk\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "controlrpc", "controller.pb.go"), []byte("package controlrpc\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		out, err := invoke([]string{"sdk", "install", "cloud-go", "--directory", project}, "", Options{CWD: project, Home: t.TempDir()})
		if err != nil || !strings.Contains(out, "example.com/backend/hostliercloud") {
			t.Fatalf("install %d: %v %s", i, err, out)
		}
	}
	for _, removed := range []string{"api.go", "grpc.go", "cron.go", "memory.go", "controlrpc"} {
		if _, err := os.Stat(filepath.Join(project, "hostliercloud", removed)); !os.IsNotExist(err) {
			t.Fatalf("legacy flat file %s survived upgrade: %v", removed, err)
		}
	}
	if source, err := os.ReadFile(filepath.Join(project, "hostliercloud", "cloudsdk.go")); err != nil || !strings.Contains(string(source), "package cloudsdk") {
		t.Fatal("Go SDK source was not installed", err)
	}
	if source, err := os.ReadFile(filepath.Join(project, "hostliercloud", "runner.go")); err != nil || !strings.Contains(string(source), "newAPIRunner") {
		t.Fatal("direct Go controller API transport was not installed", err)
	}
	for _, rel := range []string{
		"cron/cron.go",
		"cron/overrides.go",
		"memory/memory.go",
		"memory/controller.go",
		"memory/start.go",
		"internal/project/project.go",
		"internal/transport/client.go",
		"internal/transport/grpc.go",
		"internal/controlrpc/controller.pb.go",
		"internal/controlrpc/watch.go",
	} {
		if _, err := os.Stat(filepath.Join(project, "hostliercloud", rel)); err != nil {
			t.Fatalf("missing installed subpackage file %s: %v", rel, err)
		}
	}
	if mod, err := os.ReadFile(filepath.Join(project, "go.mod")); err != nil || !strings.Contains(string(mod), "gopkg.in/yaml.v3 v3.0.1") {
		t.Fatal("Go YAML dependency was not declared", err)
	}
	if sums, err := os.ReadFile(filepath.Join(project, "go.sum")); err != nil || !strings.Contains(string(sums), "gopkg.in/yaml.v3 v3.0.1 h1:") {
		t.Fatal("Go YAML dependency was not pinned", err)
	}
	consumer := `package backend
import (
    "context"
    cloud "example.com/backend/hostliercloud"
)
func sdkCapabilities(ctx context.Context, client *cloud.Client) {
    input := cloud.CreateOptions{Name: "customer", DatabaseName: "customer_db"}
    var status cloud.ApplicationStatus
    status, _ = client.Ensure(ctx, input)
    _ = status.Ready()
    _, _ = client.Start(ctx, input.Name)
    _, _ = client.Stop(ctx, input.Name)
    _, _ = client.Delete(ctx, input.Name)
    _, _ = client.Upgrade(ctx, input)
    _ = client.ConfirmLifecycle(ctx, input.Name, "operation-id")
    var inventory cloud.ControllerInventory
    inventory, _ = client.Inventory(ctx)
    _ = inventory.Operations
    _, _ = client.GetBatch(ctx, []string{input.Name})
    job, _ := client.SubmitEnsure(ctx, input, "create-one")
    _, _ = client.GetJob(ctx, job.ID)
    _ = client.WatchJob(ctx, job.ID, func(cloud.Job) error { return nil })
    _, _ = client.WaitJob(ctx, job.ID)
    _, _ = client.SubmitUpgrade(ctx, input, "upgrade-one")
    _, _ = client.SubmitStart(ctx, input.Name, "start-one")
    _, _ = client.SubmitStop(ctx, input.Name, "stop-one")
    _, _ = client.SubmitDelete(ctx, input.Name, "delete-one")
    _, _ = client.SubmitPurge(ctx, input.Name, "purge-one")
}
`
	if err := os.WriteFile(filepath.Join(project, "consumer.go"), []byte(consumer), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-mod=readonly", "./...")
	cmd.Dir = project
	cmd.Env = append(os.Environ(), "GOPROXY=off", "GOWORK=off")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("installed SDK did not build: %v: %s", err, output)
	}
	depsCmd := exec.Command("go", "list", "-mod=readonly", "-deps", ".")
	depsCmd.Dir = project
	depsCmd.Env = append(os.Environ(), "GOPROXY=off", "GOWORK=off")
	depsOut, err := depsCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps failed: %v: %s", err, depsOut)
	}
	deps := string(depsOut)
	if strings.Contains(deps, "example.com/backend/hostliercloud/cron") || strings.Contains(deps, "example.com/backend/hostliercloud/memory") {
		t.Fatalf("core SDK consumer unexpectedly pulled optional subpackages:\n%s", deps)
	}
	subpkgConsumer := `package subpkg
import (
    "context"
    cloud "example.com/backend/hostliercloud"
    "example.com/backend/hostliercloud/cron"
    "example.com/backend/hostliercloud/memory"
)
func subpackageCapabilities(ctx context.Context, c *cloud.Client, cr *cron.Client, m *memory.Client, mc *memory.Controller) {
    _, _ = c.Create(ctx, cloud.CreateOptions{
        Name: "customer-sync",
        Extensions: []cloud.CreateExtension{
            cron.WithWorkflow(cron.Workflow{Package: "billing-sync"}),
            cron.WithHTTP(cron.HTTP{URL: "https://example.com/hook"}),
        },
    })
    _, _ = cr.Status(ctx, "customer-sync")
    _, _ = cr.RunNow(ctx, "customer-sync")
    _, _ = m.ReadFile(ctx, "report.json")
    _, _ = mc.List(ctx)
}
`
	if err := os.Mkdir(filepath.Join(project, "subpkg"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "subpkg", "consumer.go"), []byte(subpkgConsumer), 0600); err != nil {
		t.Fatal(err)
	}
	subCmd := exec.Command("go", "build", "-mod=readonly", "./...")
	subCmd.Dir = project
	subCmd.Env = append(os.Environ(), "GOPROXY=off", "GOWORK=off")
	if output, err := subCmd.CombinedOutput(); err != nil {
		t.Fatalf("installed SDK subpackages did not build: %v: %s", err, output)
	}
	vetCmd := exec.Command("go", "vet", "-mod=readonly", "./...")
	vetCmd.Dir = project
	vetCmd.Env = append(os.Environ(), "GOPROXY=off", "GOWORK=off")
	if output, err := vetCmd.CombinedOutput(); err != nil {
		t.Fatalf("go vet failed on installed SDK: %v: %s", err, output)
	}
	// Verify internal SDK packages cannot be imported outside hostliercloud.
	if err := os.Mkdir(filepath.Join(project, "badimport"), 0755); err != nil {
		t.Fatal(err)
	}
	bad := "package badimport\nimport _ \"example.com/backend/hostliercloud/internal/transport\"\n"
	if err := os.WriteFile(filepath.Join(project, "badimport", "bad.go"), []byte(bad), 0600); err != nil {
		t.Fatal(err)
	}
	badCmd := exec.Command("go", "build", "-mod=readonly", "./badimport")
	badCmd.Dir = project
	badCmd.Env = append(os.Environ(), "GOPROXY=off", "GOWORK=off")
	if output, err := badCmd.CombinedOutput(); err == nil {
		t.Fatalf("expected internal transport import to be rejected, got: %s", output)
	}

}

// TestBundledCloudGoSDKRejectsUnownedPackage avoids overwriting the caller's own Go code.
func TestBundledCloudGoSDKRejectsUnownedPackage(t *testing.T) {
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, "go.mod"), []byte("module example.com/backend\n\ngo 1.26.0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(project, "hostliercloud"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := invoke([]string{"sdk", "install", "cloud-go"}, "", Options{CWD: project, Home: t.TempDir()}); err == nil {
		t.Fatal("overwrote an unowned Go package")
	}
}
