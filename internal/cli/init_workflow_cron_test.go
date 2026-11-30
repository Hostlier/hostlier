package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hostlier/internal/config"
	"hostlier/internal/model"
)

func parseInitProject(data []byte) (model.Project, error) {
	var p model.Project
	if err := config.DecodeYAML(data, &p); err != nil {
		return p, err
	}
	return config.ValidateProject(p)
}

func TestInitWorkflowCronScaffolds(t *testing.T) {
	dir := t.TempDir()
	var out, errOut bytes.Buffer
	err := RunWithOptions(context.Background(), []string{
		"init", "--kind", "cron", "--directory", dir, "--name", "sync-billing",
		"--schedule", "0 * * * *", "--workflow", "billing-sync",
		"--workflow-input", `{"mode":"incremental"}`, "--timeout", "300",
	}, strings.NewReader(""), &out, &errOut, Options{Home: t.TempDir()})
	if err != nil {
		t.Fatalf("init workflow cron failed: %v %s", err, errOut.String())
	}
	data, err := os.ReadFile(filepath.Join(dir, ".hostlier"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := parseInitProject(data)
	if err != nil {
		t.Fatalf("scaffolded .hostlier failed validation: %v\n%s", err, data)
	}
	if p.Source == nil || p.Source.Workflow == nil || p.Source.Workflow.Package != "billing-sync" || p.Source.Workflow.TimeoutSeconds != 300 {
		t.Fatalf("unexpected workflow cron scaffold: %+v", p)
	}

	// Service --add cron with --workflow.
	svcDir := t.TempDir()
	initial := "version: 2\nname: api\nsource:\n  image: example/api:1\nendpoint:\n  exposure: public\n  port: 8080\n"
	if err := os.WriteFile(filepath.Join(svcDir, ".hostlier"), []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	err = RunWithOptions(context.Background(), []string{
		"init", "--add", "cron", "--directory", svcDir, "--name", "sync",
		"--schedule", "@hourly", "--workflow", "billing-sync",
	}, strings.NewReader(""), &out, &errOut, Options{Home: t.TempDir()})
	if err != nil {
		t.Fatalf("init --add cron --workflow failed: %v %s", err, errOut.String())
	}
	data, err = os.ReadFile(filepath.Join(svcDir, ".hostlier"))
	if err != nil {
		t.Fatal(err)
	}
	svc, err := parseInitProject(data)
	if err != nil {
		t.Fatalf("updated service .hostlier invalid: %v\n%s", err, data)
	}
	if svc.Cron["sync"].Workflow == nil || svc.Cron["sync"].Workflow.Package != "billing-sync" {
		t.Fatalf("unexpected attached workflow cron: %+v", svc.Cron["sync"])
	}

	// Standalone HTTP cron scaffold (--http-url).
	httpDir := t.TempDir()
	out.Reset()
	errOut.Reset()
	err = RunWithOptions(context.Background(), []string{
		"init", "--kind", "cron", "--directory", httpDir, "--name", "ping-api",
		"--schedule", "*/5 * * * *", "--http-url", "https://api.example.com/sync",
		"--http-method", "POST", "--http-body", `{"ok":true}`, "--timeout", "30",
	}, strings.NewReader(""), &out, &errOut, Options{Home: t.TempDir()})
	if err != nil {
		t.Fatalf("init HTTP cron failed: %v %s", err, errOut.String())
	}
	data, err = os.ReadFile(filepath.Join(httpDir, ".hostlier"))
	if err != nil {
		t.Fatal(err)
	}
	hp, err := parseInitProject(data)
	if err != nil {
		t.Fatalf("scaffolded HTTP cron .hostlier invalid: %v\n%s", err, data)
	}
	if hp.HTTP == nil || hp.HTTP.Method != "POST" || hp.HTTP.URL != "https://api.example.com/sync" || hp.HTTP.TimeoutSeconds != 30 {
		t.Fatalf("unexpected HTTP cron scaffold: %+v", hp.HTTP)
	}
}
