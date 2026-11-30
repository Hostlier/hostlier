package controller

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hostlier/internal/client"
	cloud "hostlier/packages/cloud-sdk-go"
)

// Exercise the SDK's state journal against the real controller through native
// gRPC. Separate SDK transport tests verify its built-in device-signed adapter.
type provisioningSDKRunner struct{ api *client.Client }

func (r provisioningSDKRunner) Run(ctx context.Context, args []string, _ string) (cloud.Result, error) {
	if len(args) < 2 || args[0] != "status" {
		return cloud.Result{}, errors.New("unexpected SDK command")
	}
	var data json.RawMessage
	err := r.api.Request(ctx, "GET", "/v1/apps/"+args[1], nil, &data)
	return cloud.Result{Stdout: string(data)}, err
}
func (r provisioningSDKRunner) SubmitJob(ctx context.Context, body json.RawMessage) (cloud.Job, error) {
	var job cloud.Job
	err := r.api.Request(ctx, "POST", "/v1/provisioning", body, &job)
	return job, err
}
func (r provisioningSDKRunner) GetJob(ctx context.Context, id string) (cloud.Job, error) {
	var job cloud.Job
	err := r.api.Request(ctx, "GET", "/v1/provisioning/"+id, nil, &job)
	return job, err
}
func (r provisioningSDKRunner) WatchJob(ctx context.Context, id string, observe func(cloud.Job) error) error {
	return r.api.WatchJob(ctx, "", "/v1/provisioning/"+id, func(raw json.RawMessage) error {
		var job cloud.Job
		if err := json.Unmarshal(raw, &job); err != nil {
			return err
		}
		return observe(job)
	})
}

func TestProvisioningSDKEndToEnd(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, nil)
	defer closeController(t, c)
	pub, key, _ := ed25519.GenerateKey(nil)
	paired, _, _ := pairWithKey(t, c, deploymentScope{}, pub, key)
	remote, _, _ := grpcFixture(t, c, client.EncodeDeviceCredential(paired.Token, key))
	runner := provisioningSDKRunner{api: remote}
	root := t.TempDir()
	bundle := filepath.Join(root, "vendor.hostlier")
	original := "version: 1\nname: template\nimage: example/image:1\nport: 3000\nroute: template.example.com\n"
	if err := os.WriteFile(bundle, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	options := cloud.Options{BundlePath: bundle, StateDirectory: filepath.Join(root, "state"), Runner: runner}
	sdk, err := cloud.Open(options)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	input := cloud.CreateOptions{Name: "customer", Route: "customer.example.com"}
	job, err := sdk.SubmitEnsure(ctx, input, "create-one")
	if err != nil {
		t.Fatal(err)
	}
	sdk, err = cloud.Open(options) // The submitting Registry process is gone.
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sdk.WaitJob(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	// The legacy verifier consumes the finalized controller-normalized spec.
	if _, err := sdk.Ensure(ctx, input); err != nil {
		t.Fatal(err)
	}
	job, err = sdk.SubmitEnsure(ctx, input, "verify-existing")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sdk.WaitJob(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	for _, submit := range []func(context.Context, string, string) (cloud.Job, error){sdk.SubmitStop, sdk.SubmitStart, sdk.SubmitDelete, sdk.SubmitStart} {
		job, err = submit(ctx, input.Name, random())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sdk.WaitJob(ctx, job.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(bundle, []byte(strings.Replace(original, "image:1", "image:2", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	next, err := cloud.Open(options)
	if err != nil {
		t.Fatal(err)
	}
	input.Environment = map[string]string{"FEATURE": "enabled"}
	job, err = next.SubmitUpgrade(ctx, input, "upgrade-one")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := next.WaitJob(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := sdk.SubmitStop(ctx, input.Name, "old-bundle"); err == nil {
		t.Fatal("old bundle changed upgraded state")
	}
	job, err = next.SubmitPurge(ctx, input.Name, "purge-one")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := next.WaitJob(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "state", input.Name, "retired.json")); err != nil {
		t.Fatal(err)
	}
}
