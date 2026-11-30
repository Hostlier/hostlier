package cloudsdk

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCloudSDKWorkflowCronOptionsAndConfirmedSpec(t *testing.T) {
	dir := t.TempDir()
	bundle := filepath.Join(dir, "cron.hostlier")
	yaml := "version: 2\nkind: cron\nname: sync\nschedule: '0 * * * *'\nsource:\n  workflow:\n    package: default-sync\n"
	if err := os.WriteFile(bundle, []byte(yaml), 0600); err != nil {
		t.Fatal(err)
	}
	client, err := Open(Options{BundlePath: bundle, StateDirectory: filepath.Join(dir, "state"), Runner: &fakeRunner{}})
	if err != nil {
		t.Fatalf("Open workflow cron bundle failed: %v", err)
	}
	project, err := client.createProject(CreateOptions{
		Name: "customer-sync",
		CronWorkflow: &CronWorkflow{
			Package:        "billing-sync",
			Input:          map[string]any{"mode": "incremental"},
			TimeoutSeconds: 600,
		},
	})
	if err != nil {
		t.Fatalf("createProject with CronWorkflow failed: %v", err)
	}
	source := project["source"].(map[string]any)
	wf := source["workflow"].(map[string]any)
	if wf["package"] != "billing-sync" || wf["timeoutSeconds"] != 600 {
		t.Fatalf("unexpected cron workflow spec: %+v", wf)
	}

	// confirmedSpec accepts a pinned workflow digest on a standalone workflow cron.
	digest := strings.Repeat("a", 64)
	wf["digest"] = digest
	if _, err := confirmedSpec(ApplicationStatus{Name: "customer-sync", Spec: project}); err != nil {
		t.Fatalf("confirmedSpec rejected pinned workflow cron: %v", err)
	}
	wf["digest"] = "not-a-digest"
	if _, err := confirmedSpec(ApplicationStatus{Name: "customer-sync", Spec: project}); err == nil {
		t.Fatal("confirmedSpec accepted invalid workflow digest")
	}

	// Service-attached cron workflow override.
	svcBundle := filepath.Join(dir, "svc.hostlier")
	svcYAML := "version: 2\nname: api\nsource:\n  image: example/api:1\nendpoint:\n  exposure: public\n  port: 8080\ncron:\n  sync:\n    schedule: '@hourly'\n    command: ['/app/old']\n"
	if err := os.WriteFile(svcBundle, []byte(svcYAML), 0600); err != nil {
		t.Fatal(err)
	}
	svcClient, err := Open(Options{BundlePath: svcBundle, StateDirectory: filepath.Join(dir, "svc-state"), Runner: &fakeRunner{}})
	if err != nil {
		t.Fatal(err)
	}
	svcProj, err := svcClient.createProject(CreateOptions{
		Name:  "customer-api",
		Route: "customer.apps.example.com",
		CronWorkflows: map[string]CronWorkflow{
			"sync": {Package: "billing-sync", Input: map[string]any{"tenant": "acme"}},
		},
	})
	if err != nil {
		t.Fatalf("createProject with CronWorkflows failed: %v", err)
	}
	syncJob := svcProj["cron"].(map[string]any)["sync"].(map[string]any)
	if _, hasCmd := syncJob["command"]; hasCmd {
		t.Fatal("overriding service cron with workflow left command behind")
	}
	if syncJob["workflow"].(map[string]any)["package"] != "billing-sync" {
		t.Fatalf("unexpected service cron workflow: %+v", syncJob)
	}

	// HTTP cron override on standalone cron bundle.
	httpProj, err := client.createProject(CreateOptions{
		Name: "customer-ping",
		CronHTTP: &CronHTTP{
			Method:         "POST",
			URL:            "https://api.example.com/sync",
			Headers:        map[string]string{"Content-Type": "application/json"},
			Body:           `{"tenant":"acme"}`,
			TimeoutSeconds: 30,
		},
	})
	if err != nil {
		t.Fatalf("createProject with CronHTTP failed: %v", err)
	}
	if _, err := confirmedSpec(ApplicationStatus{Name: "customer-ping", Spec: httpProj}); err != nil {
		t.Fatalf("confirmedSpec rejected HTTP cron: %v", err)
	}
}
