package cron_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cloudsdk "hostlier/packages/cloud-sdk-go"
	"hostlier/packages/cloud-sdk-go/cron"
	sdkproject "hostlier/packages/cloud-sdk-go/internal/project"
)

type captureCronRunner struct {
	deployed map[string]any
}

func (r *captureCronRunner) Run(_ context.Context, args []string, _ string) (cloudsdk.Result, error) {
	if len(args) == 0 {
		return cloudsdk.Result{}, errors.New("missing args")
	}
	switch args[0] {
	case "validate":
		return cloudsdk.Result{Stdout: `{"valid":true}`}, nil
	case "deploy":
		data, err := os.ReadFile(args[2])
		if err != nil {
			return cloudsdk.Result{}, err
		}
		spec, err := sdkproject.Parse(data)
		if err != nil {
			return cloudsdk.Result{}, err
		}
		if spec["kind"] == "cron" {
			if source, ok := spec["source"].(map[string]any); ok {
				if wf, ok := source["workflow"].(map[string]any); ok {
					wf["digest"] = strings.Repeat("a", 64)
				}
			}
		} else {
			image := "example/api@sha256:" + strings.Repeat("b", 64)
			spec["image"] = image
			if source, ok := spec["source"].(map[string]any); ok {
				source["image"] = image
			}
		}
		r.deployed = spec
		return cloudsdk.Result{Stdout: `{}`}, nil
	case "status":
		status := map[string]any{"name": r.deployed["name"], "status": "scheduled", "spec": r.deployed}
		if r.deployed["kind"] != "cron" {
			status["status"] = "running"
			status["url"] = "https://customer.apps.example.com"
		}
		raw, _ := json.Marshal(status)
		return cloudsdk.Result{Stdout: string(raw)}, nil
	default:
		return cloudsdk.Result{}, errors.New("unexpected command")
	}
}

func TestCloudSDKWorkflowCronExtensionsAndConfirmedSpec(t *testing.T) {
	dir := t.TempDir()
	bundle := filepath.Join(dir, "cron.hostlier")
	yaml := "version: 2\nkind: cron\nname: sync\nschedule: '0 * * * *'\nsource:\n  workflow:\n    package: default-sync\n"
	if err := os.WriteFile(bundle, []byte(yaml), 0600); err != nil {
		t.Fatal(err)
	}
	runner := &captureCronRunner{}
	client, err := cloudsdk.Open(cloudsdk.Options{BundlePath: bundle, StateDirectory: filepath.Join(dir, "state"), Runner: runner})
	if err != nil {
		t.Fatalf("Open workflow cron bundle failed: %v", err)
	}
	ctx := context.Background()
	if _, err := client.Create(ctx, cloudsdk.CreateOptions{
		Name: "customer-sync",
		Extensions: []cloudsdk.CreateExtension{
			cron.WithWorkflow(cron.Workflow{
				Package:        "billing-sync",
				Input:          map[string]any{"mode": "incremental"},
				TimeoutSeconds: 600,
			}),
		},
	}); err != nil {
		t.Fatalf("Create with cron.WithWorkflow failed: %v", err)
	}
	source := runner.deployed["source"].(map[string]any)
	wf := source["workflow"].(map[string]any)
	if wf["package"] != "billing-sync" || wf["timeoutSeconds"] != 600 {
		t.Fatalf("unexpected cron workflow spec: %+v", wf)
	}

	// Service-attached cron workflow override.
	svcBundle := filepath.Join(dir, "svc.hostlier")
	svcYAML := "version: 2\nname: api\nsource:\n  image: example/api:1\nendpoint:\n  exposure: public\n  port: 8080\ncron:\n  sync:\n    schedule: '@hourly'\n    command: ['/app/old']\n"
	if err := os.WriteFile(svcBundle, []byte(svcYAML), 0600); err != nil {
		t.Fatal(err)
	}
	svcRunner := &captureCronRunner{}
	svcClient, err := cloudsdk.Open(cloudsdk.Options{BundlePath: svcBundle, StateDirectory: filepath.Join(dir, "svc-state"), Runner: svcRunner})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svcClient.Create(ctx, cloudsdk.CreateOptions{
		Name:  "customer-api",
		Route: "customer.apps.example.com",
		Extensions: []cloudsdk.CreateExtension{
			cron.WithWorkflows(map[string]cron.Workflow{
				"sync": {Package: "billing-sync", Input: map[string]any{"tenant": "acme"}},
			}),
		},
	}); err != nil {
		t.Fatalf("Create with cron.WithWorkflows failed: %v", err)
	}
	syncJob := svcRunner.deployed["cron"].(map[string]any)["sync"].(map[string]any)
	if _, hasCmd := syncJob["command"]; hasCmd {
		t.Fatal("overriding service cron with workflow left command behind")
	}
	if syncJob["workflow"].(map[string]any)["package"] != "billing-sync" {
		t.Fatalf("unexpected service cron workflow: %+v", syncJob)
	}

	// HTTP cron override on standalone cron bundle.
	httpRunner := &captureCronRunner{}
	httpClient, err := cloudsdk.Open(cloudsdk.Options{BundlePath: bundle, StateDirectory: filepath.Join(dir, "http-state"), Runner: httpRunner})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := httpClient.Create(ctx, cloudsdk.CreateOptions{
		Name: "customer-ping",
		Extensions: []cloudsdk.CreateExtension{
			cron.WithHTTP(cron.HTTP{
				Method:         "POST",
				URL:            "https://api.example.com/sync",
				Headers:        map[string]string{"Content-Type": "application/json"},
				Body:           `{"tenant":"acme"}`,
				TimeoutSeconds: 30,
			}),
		},
	}); err != nil {
		t.Fatalf("Create with cron.WithHTTP failed: %v", err)
	}
	httpTarget := httpRunner.deployed["http"].(map[string]any)
	if httpTarget["url"] != "https://api.example.com/sync" || httpTarget["method"] != "POST" {
		t.Fatalf("unexpected HTTP cron target: %+v", httpTarget)
	}

	// Overriding an HTTP cron bundle with WithWorkflow clears http, and caller map
	// mutations after constructing an Override do not change retained intent.
	httpCronBundle := filepath.Join(dir, "http-cron.hostlier")
	httpCronYAML := "version: 2\nkind: cron\nname: ping\nschedule: '*/5 * * * *'\nhttp:\n  url: https://default.example.com/ping\n"
	if err := os.WriteFile(httpCronBundle, []byte(httpCronYAML), 0600); err != nil {
		t.Fatal(err)
	}
	wfOverHTTPRunner := &captureCronRunner{}
	wfOverHTTPClient, err := cloudsdk.Open(cloudsdk.Options{BundlePath: httpCronBundle, StateDirectory: filepath.Join(dir, "wf-over-http"), Runner: wfOverHTTPRunner})
	if err != nil {
		t.Fatal(err)
	}
	mutableInput := map[string]any{"tenant": "acme"}
	ext := cron.WithWorkflow(cron.Workflow{Package: "billing-sync", Input: mutableInput})
	mutableInput["tenant"] = "mutated-after-construction"
	opts := cloudsdk.CreateOptions{Name: "customer-wf", Extensions: []cloudsdk.CreateExtension{ext}}
	if _, err := wfOverHTTPClient.Create(ctx, opts); err != nil {
		t.Fatalf("Create workflow over HTTP cron failed: %v", err)
	}
	if _, hasHTTP := wfOverHTTPRunner.deployed["http"]; hasHTTP {
		t.Fatal("overriding HTTP cron with WithWorkflow left http target behind")
	}
	deployedInput := wfOverHTTPRunner.deployed["source"].(map[string]any)["workflow"].(map[string]any)["input"].(map[string]any)
	if deployedInput["tenant"] != "acme" {
		t.Fatalf("caller map mutation leaked into Override: %+v", deployedInput)
	}
	if _, err := wfOverHTTPClient.Ensure(ctx, opts); err != nil {
		t.Fatalf("Ensure after caller map mutation failed: %v", err)
	}
}
