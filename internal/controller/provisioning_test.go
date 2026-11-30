package controller

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"hostlier/internal/client"
	"hostlier/internal/model"
)

func provisioningIntent(id string) provisioningRequest {
	spec := project()
	return provisioningRequest{RequestID: id, Name: spec.Name, Action: "ensure", BundleDigest: strings.Repeat("b", 64), Spec: &spec}
}

func awaitProvisioning(t *testing.T, api *client.Client, id string, predicate func(provisioningView) bool) provisioningView {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		var job provisioningView
		if err := api.Request(ctx, "GET", "/v1/provisioning/"+id, nil, &job); err != nil {
			t.Fatal(err)
		}
		if predicate(job) {
			return job
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("provisioning did not reach expected state")
	return provisioningView{}
}

func TestProvisioningGRPCAcceptanceApprovalAndReconnect(t *testing.T) {
	runtime := &recordingRuntime{gate: make(chan struct{})}
	defer close(runtime.gate)
	c := newTestController(t, t.TempDir(), runtime, nil)
	defer closeController(t, c)
	f := attachHumanFixture(t, c)
	remote, server, _ := grpcFixture(t, c, f.token)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	input := provisioningIntent("same-request")
	var accepted provisioningView
	if err := remote.Request(ctx, "POST", "/v1/provisioning", input, &accepted); err != nil {
		t.Fatal(err)
	}
	if accepted.ID == "" {
		t.Fatal(accepted)
	}
	job := awaitProvisioning(t, remote, accepted.ID, func(j provisioningView) bool { return j.ApprovalID != "" || !provisioningActive(j.Status) })
	if job.Status != "pending" {
		t.Fatalf("not awaiting approval: %+v", job)
	}
	runtime.mu.Lock()
	calls := runtime.calls
	runtime.mu.Unlock()
	if calls != 0 {
		t.Fatal("executed without approval")
	}
	c.mu.Lock()
	stored := c.state.ProvisioningJobs[job.ID]
	if c.state.Version != 6 {
		t.Fatalf("durable jobs require state version 6, got %d", c.state.Version)
	}
	if strings.Contains(stored.Intent, "example/image") {
		t.Fatal("plaintext intent")
	}
	c.mu.Unlock()
	var repeated provisioningView
	if err := remote.Request(ctx, "POST", "/v1/provisioning", input, &repeated); err != nil || repeated.ID != job.ID {
		t.Fatal(repeated, err)
	}
	conflict := input
	conflict.BundleDigest = strings.Repeat("c", 64)
	if err := remote.Request(ctx, "POST", "/v1/provisioning", conflict, &repeated); err == nil {
		t.Fatal("accepted changed idempotency intent")
	}
	other := testCredentials(c, "other")
	stranger, _, _ := grpcFixture(t, c, other["token"].(string))
	if err := stranger.Request(ctx, "GET", "/v1/provisioning/"+job.ID, nil, &repeated); err == nil {
		t.Fatal("cross-actor receipt leak")
	}
	// Approval from the normal UI/CLI must attach the job even if that caller executes first.
	var approval map[string]any
	if err := remote.Request(ctx, "GET", "/v1/approvals/"+job.ApprovalID, nil, &approval); err != nil {
		t.Fatal(err)
	}
	status, result := approveFixtureRequest(t, f, approval)
	if status != 200 {
		t.Fatal(status, result)
	}
	running := awaitProvisioning(t, remote, job.ID, func(j provisioningView) bool { return j.OperationID != "" })
	c.mu.Lock()
	op := c.state.Operations[running.OperationID]
	linked := op.JobID
	c.mu.Unlock()
	if linked != job.ID {
		t.Fatal("operation did not retain job ownership")
	}
	// Cancellation abandons observation, not accepted work.
	watchCtx, stop := context.WithCancel(ctx)
	err := remote.WatchJob(watchCtx, "", "/v1/provisioning/"+job.ID, func(raw json.RawMessage) error { stop(); return nil })
	if err == nil {
		t.Fatal("cancelled watch unexpectedly completed")
	}
	server.CloseClientConnections()
	runtime.gate <- struct{}{}
	var terminal provisioningView
	if err := remote.WatchJob(ctx, "", "/v1/provisioning/"+job.ID, func(raw json.RawMessage) error { return json.Unmarshal(raw, &terminal) }); err != nil {
		t.Fatal(err)
	}
	if terminal.Status != "succeeded" || len(terminal.Application) == 0 {
		t.Fatalf("%+v", terminal)
	}
	runtime.mu.Lock()
	calls = runtime.calls
	runtime.mu.Unlock()
	if calls != 1 {
		t.Fatalf("executed %d times", calls)
	}
}

func TestProvisioningAllAccessLifecycleAndDrift(t *testing.T) {
	runtime := &recordingRuntime{}
	c := newTestController(t, t.TempDir(), runtime, nil)
	defer closeController(t, c)
	api, _, _ := pairedScopeFixture(t, c, deploymentScope{})
	ctx := context.Background()
	input := provisioningIntent("create")
	var accepted provisioningView
	if err := api.Request(ctx, "POST", "/v1/provisioning", input, &accepted); err != nil {
		t.Fatal(err)
	}
	job := awaitProvisioning(t, api, accepted.ID, func(j provisioningView) bool { return !provisioningActive(j.Status) })
	if job.Status != "succeeded" {
		t.Fatalf("%+v", job)
	}
	input.RequestID = "verify"
	if err := api.Request(ctx, "POST", "/v1/provisioning", input, &accepted); err != nil {
		t.Fatal(err)
	}
	job = awaitProvisioning(t, api, accepted.ID, func(j provisioningView) bool { return !provisioningActive(j.Status) })
	if job.Status != "succeeded" {
		t.Fatalf("ensure retry: %+v", job)
	}
	for _, action := range []string{"stop", "start", "delete", "start", "upgrade", "purge"} {
		c.mu.Lock()
		expected := c.state.Applications[input.Name].Spec
		c.mu.Unlock()
		mutation := provisioningRequest{RequestID: action + random()[:8], Action: action, Name: input.Name, BundleDigest: input.BundleDigest, Expected: &expected}
		if action == "upgrade" {
			desired := expected
			desired.Env = map[string]string{"NEW": "true"}
			mutation.Spec = &desired
		}
		if err := api.Request(ctx, "POST", "/v1/provisioning", mutation, &accepted); err != nil {
			t.Fatal(action, err)
		}
		job = awaitProvisioning(t, api, accepted.ID, func(j provisioningView) bool { return !provisioningActive(j.Status) })
		if job.Status != "succeeded" {
			t.Fatalf("%s: %+v", action, job)
		}
	}
	input.RequestID = "reuse-purged"
	if err := api.Request(ctx, "POST", "/v1/provisioning", input, &accepted); err != nil {
		t.Fatal(err)
	}
	job = awaitProvisioning(t, api, accepted.ID, func(j provisioningView) bool { return !provisioningActive(j.Status) })
	if job.Status != "failed" || job.Error.Code != "CONFIG_CHANGED" {
		t.Fatalf("reused purged name: %+v", job)
	}
}

func TestProvisioningRestartCheckpoints(t *testing.T) {
	for _, phase := range []string{"queued", "planning", "approval", "operation-queued", "operation-running", "operation-succeeded"} {
		t.Run(phase, func(t *testing.T) {
			dir := t.TempDir()
			runtime := &recordingRuntime{}
			c := newTestController(t, dir, runtime, nil)
			input := provisioningIntent("restart-request")
			c.mu.Lock()
			raw, _ := json.Marshal(input)
			sealed, err := c.store.Encrypt(string(raw))
			if err != nil {
				t.Fatal(err)
			}
			job := &ProvisioningJob{ID: "restart-job", Actor: "local", RequestID: input.RequestID, Name: input.Name, Action: "ensure", BundleDigest: input.BundleDigest, Intent: sealed, Status: "queued", Phase: phase}
			c.state.ProvisioningJobs[job.ID] = job
			if phase == "approval" {
				if err := c.planProvisioning(job, input); err != nil {
					t.Fatal(err)
				}
			}
			if strings.HasPrefix(phase, "operation-") {
				spec := *input.Spec
				spec.Image = "example/image@sha256:" + strings.Repeat("a", 64)
				op := &Operation{ID: "restart-operation", JobID: job.ID, Actor: "local", Name: input.Name, Kind: "deploy", Status: strings.TrimPrefix(phase, "operation-"), Spec: spec}
				job.OperationID = op.ID
				job.Phase = "execution"
				job.Status = "running"
				c.state.Operations[op.ID] = op
				if op.Status == "succeeded" {
					c.state.Applications[input.Name] = &Application{Deployment: model.Deployment{Name: input.Name, Status: "running", URL: spec.Route}, Spec: spec, Revision: op.ID}
				}
			}
			if err := c.store.Save(c.state); err != nil {
				t.Fatal(err)
			}
			c.mu.Unlock()
			closeController(t, c)
			resumed := newTestController(t, dir, runtime, nil)
			defer closeController(t, resumed)
			deadline := time.Now().Add(5 * time.Second)
			var status string
			for time.Now().Before(deadline) {
				resumed.mu.Lock()
				status = resumed.state.ProvisioningJobs[job.ID].Status
				resumed.mu.Unlock()
				if !provisioningActive(status) {
					break
				}
				time.Sleep(time.Millisecond)
			}
			expected := "succeeded"
			if phase == "planning" || phase == "operation-running" {
				expected = "needs_attention"
			}
			if status != expected {
				t.Fatalf("status %s, expected %s", status, expected)
			}
			runtime.mu.Lock()
			calls := runtime.calls
			runtime.mu.Unlock()
			expectedCalls := 0
			if phase == "queued" || phase == "approval" || phase == "operation-queued" {
				expectedCalls = 1
			}
			if calls != expectedCalls {
				t.Fatalf("runtime calls %d, expected %d", calls, expectedCalls)
			}
		})
	}
}

func TestProvisioningRevocationAndScope(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, nil)
	defer closeController(t, c)
	scoped, _, _ := pairedFixture(t, c)
	if err := scoped.Request(context.Background(), "POST", "/v1/provisioning", provisioningIntent("denied"), nil); err == nil {
		t.Fatal("restricted credential bypassed route scope")
	}
	// A recorded queued job rechecks its owner's current authority before planning.
	c.mu.Lock()
	input := provisioningIntent("revoked")
	raw, _ := json.Marshal(input)
	sealed, _ := c.store.Encrypt(string(raw))
	job := &ProvisioningJob{ID: "revoked", Actor: "missing-device", Name: input.Name, Action: input.Action, BundleDigest: input.BundleDigest, Intent: sealed, Status: "queued", Phase: "queued"}
	c.state.ProvisioningJobs[job.ID] = job
	_, err := c.advanceProvisioning(job)
	c.mu.Unlock()
	var denied *model.Error
	if !errors.As(err, &denied) || denied.Code != "UNAUTHORIZED" {
		t.Fatal(err)
	}
}

func TestProvisioningRejectedApprovalDoesNotExecute(t *testing.T) {
	runtime := &recordingRuntime{}
	c := newTestController(t, t.TempDir(), runtime, nil)
	defer closeController(t, c)
	fixture := attachHumanFixture(t, c)
	remote, _, _ := grpcFixture(t, c, fixture.token)
	var accepted provisioningView
	if err := remote.Request(context.Background(), "POST", "/v1/provisioning", provisioningIntent("reject"), &accepted); err != nil {
		t.Fatal(err)
	}
	job := awaitProvisioning(t, remote, accepted.ID, func(j provisioningView) bool { return j.ApprovalID != "" })
	// Model the durable result of the existing owner-decision ceremony.
	c.mu.Lock()
	c.state.HumanApprovals[job.ApprovalID].Status = "rejected"
	err := c.store.Save(c.state)
	c.signalJobChange()
	c.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	job = awaitProvisioning(t, remote, job.ID, func(j provisioningView) bool { return !provisioningActive(j.Status) })
	if job.Status != "failed" || job.Error == nil || job.Error.Code != "APPROVAL_REJECTED" || job.OperationID != "" {
		t.Fatalf("rejected request was not a definitive failure: %+v", job)
	}
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if runtime.calls != 0 {
		t.Fatal("rejected request reached runtime")
	}
}

func TestProvisioningLifecycleCompletionRejectsDrift(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, nil)
	defer closeController(t, c)
	c.mu.Lock()
	defer c.mu.Unlock()
	expected := project()
	request := provisioningRequest{Name: expected.Name, Action: "stop", Expected: &expected}
	raw, _ := json.Marshal(request)
	sealed, err := c.store.Encrypt(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	job := &ProvisioningJob{ID: "stop-job", Name: expected.Name, Actor: "local", Action: "stop", Intent: sealed, OperationID: "stop-operation", Status: "running"}
	c.state.Operations[job.OperationID] = &Operation{ID: job.OperationID, JobID: job.ID, Name: job.Name, Actor: job.Actor, Kind: "action", Action: "stop", Status: "succeeded"}
	changed := expected
	changed.Image = "changed/image:2"
	c.state.Applications[job.Name] = &Application{Spec: changed}
	_, err = c.observeProvisioningOperation(job)
	if err == nil {
		t.Fatal("captured another deployment as this job's completion")
	}
	c.failProvisioning(job, err)
	if job.Status != "needs_attention" || job.Error.Code != "CONFIG_CHANGED" {
		t.Fatalf("unexpected drift result: %+v", job)
	}
}
