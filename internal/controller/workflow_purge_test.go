package controller

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hostlier/internal/model"

	"hostlier/pkg/workflow"
)

// workflowFixturePurge checks the private request and simulates losing the first package acknowledgement.
func workflowFixturePurge(req workflow.Request) int {
	path, _ := req.Step.Config["journal"].(string)
	var previous map[string]string
	// Neither a command alone nor a new plan without prior ownership can delete anything.
	if req.Step.Package != "postgres" || req.Step.Config["dropOnPurge"] != true ||
		json.Unmarshal(req.Previous, &previous) != nil || previous["owned"] != req.Key ||
		req.Secrets["connection"] != "private-token" || len(req.Prepared) == 0 {
		return 3
	}
	// Mark a partial result on the first call so the retry must recover the same ownership evidence.
	if _, err := os.Stat(path + ".partial"); os.IsNotExist(err) {
		_ = os.WriteFile(path+".partial", []byte(req.Key), 0600)
		return 4
	}
	// Success must be an unambiguous purge response.
	if json.NewEncoder(os.Stdout).Encode(workflow.Response{Version: 1, Purged: true}) != nil {
		return 5
	}
	return 0
}

type singlePurgeRuntime struct {
	recordingRuntime
	removed bool
}

// Action models a real runtime that forgets an application after permanent teardown.
func (r *singlePurgeRuntime) Action(_ context.Context, _, _ string, ac model.ActionContext) error {
	// A retry must not require the removed runtime to still exist.
	if r.removed {
		return errors.New("application already removed")
	}
	// Retain keeps the runtime identity available for the first permanent delete.
	r.removed = ac.Purge
	return nil
}

// TestProvisioningPostgresPurge covers the SDK job endpoint, retained delete, package failure and retry.
func TestProvisioningPostgresPurge(t *testing.T) {
	dir := t.TempDir()
	installWorkflowFixture(t, dir)
	// Use the same bounded process bridge as a production postgres installation.
	if err := os.Link(filepath.Join(dir, "packages", "aiven"), filepath.Join(dir, "packages", "postgres")); err != nil {
		t.Fatal(err)
	}
	c := newTestController(t, dir, &singlePurgeRuntime{}, nil)
	defer closeController(t, c)
	_, _ = call(t, c, true, "PUT", "/v1/secrets/pg-admin", map[string]any{"value": "private-token", "requestId": "secret"}, "")
	api, _, _ := pairedScopeFixture(t, c, deploymentScope{})
	input := provisioningIntent("create")
	journal := filepath.Join(dir, "database")
	input.Spec.Workflow = &workflow.Spec{Steps: []workflow.Step{{
		ID: "database", Package: "postgres", Secrets: map[string]string{"connection": "pg-admin"},
		Config: map[string]any{"mode": "new-database", "dropOnPurge": true, "journal": journal},
	}}, Bindings: map[string]string{"DATABASE_URL": "database.url"}}
	// Drive durable controller jobs through the same API used by the SDK.
	submit := func(req provisioningRequest) provisioningView {
		t.Helper()
		var accepted provisioningView
		// Each retry uses a new intent and must be independently accepted.
		if err := api.Request(t.Context(), "POST", "/v1/provisioning", req, &accepted); err != nil {
			t.Fatal(err)
		}
		// The race build launches multiple instrumented package subprocesses for a single approval.
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		// Wait for a durable terminal job without consuming the controller's execution budget.
		for {
			var job provisioningView
			// Transport failures and timeouts must fail the test even if the last receipt was queued.
			if err := api.Request(ctx, "GET", "/v1/provisioning/"+accepted.ID, nil, &job); err != nil {
				t.Fatal(err)
			}
			// Inspect ownership only after the controller has persisted the outcome.
			if !provisioningActive(job.Status) {
				return job
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	// A successful deployment is the only source of cleanup authority.
	if job := submit(input); job.Status != "succeeded" {
		t.Fatal(job.Status, job.Error)
	}
	c.mu.Lock()
	expected := c.state.Applications[input.Name].Spec
	key := c.state.WorkflowNamespace + "/" + input.Name + "/database"
	c.mu.Unlock()
	input.Spec, input.Expected = nil, &expected
	input.RequestID, input.Action = "retain", "delete"
	// Retained delete must never send the destructive package request.
	if job := submit(input); job.Status != "succeeded" {
		t.Fatal(job.Status, job.Error)
	}
	// Detect package invocation even when it would have failed.
	if _, err := os.Stat(journal + ".partial"); !os.IsNotExist(err) {
		t.Fatal("retain invoked purge")
	}
	input.RequestID, input.Action = "purge1", "purge"
	// A failed package must prevent retirement even after runtime teardown.
	if job := submit(input); job.Status != "failed" || job.Error == nil || job.Error.Code != "PACKAGE_PURGE_FAILED" {
		t.Fatal(job.Status, job.Error)
	}
	c.mu.Lock()
	retained := c.state.Applications[input.Name] != nil && c.state.WorkflowRecords[key] != nil && c.state.WorkflowRecords[key].Status == "purging"
	c.mu.Unlock()
	// Failed cleanup must never expose a reusable successful database receipt.
	if !retained {
		t.Fatal("lost cleanup evidence")
	}
	input.RequestID = "purge2"
	// The next purge can complete the original package cleanup.
	if job := submit(input); job.Status != "succeeded" {
		t.Fatal(job.Status, job.Error)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// Only this tenant's ownership may be retired. The shared credential remains.
	if c.state.Applications[input.Name] != nil || c.state.WorkflowRecords[key] != nil || c.state.Secrets["pg-admin"] == nil {
		t.Fatal("wrong ownership after purge")
	}
}

// TestPostgresPurgeRequiresOptIn ensures neither a BYO URL nor a legacy workflow resolves private inputs.
func TestPostgresPurgeRequiresOptIn(t *testing.T) {
	c := &Controller{}
	app := &Application{Spec: project()}
	app.Spec.Env = map[string]string{"POSTGRES_URL": "customer-owned"}
	// Lack of a provisioning step means there is no Hostlier database ownership.
	if tasks, err := c.postgresPurges(app); err != nil || len(tasks) != 0 {
		t.Fatal("customer database scheduled for cleanup")
	}
	app.Spec.Workflow = &workflow.Spec{Steps: []workflow.Step{{Package: "postgres", Config: map[string]any{"mode": "new-database"}}}}
	// No default or later template change may authorize a destructive migration.
	if tasks, err := c.postgresPurges(app); err != nil || len(tasks) != 0 {
		t.Fatal("legacy database scheduled for cleanup")
	}
}
