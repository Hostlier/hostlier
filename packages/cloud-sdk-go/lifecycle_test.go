package cloudsdk

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdkproject "hostlier/packages/cloud-sdk-go/internal/project"
)

func TestEnsureRetainsCreateIntent(t *testing.T) {
	client, runner, root := testClient(t)
	ctx := context.Background()
	input := CreateOptions{Name: "acme-app", Route: "acme.apps.example.com", Environment: map[string]string{"CUSTOMER_ID": "acme"}}
	runner.statusReady = true
	status, err := client.Ensure(ctx, input)
	if err != nil || !status.Ready() {
		t.Fatal(status, err)
	}
	if _, err := client.Ensure(ctx, input); err != nil {
		t.Fatal(err)
	}
	deploys := 0
	for _, call := range runner.calls {
		if call[0] == "deploy" {
			deploys++
		}
	}
	if deploys != 1 {
		t.Fatalf("deployed %d times", deploys)
	}
	changed := input
	changed.Route = "other.apps.example.com"
	if _, err := client.Ensure(ctx, changed); err == nil {
		t.Fatal("accepted changed create intent")
	}
	runner.deployed["env"].(map[string]any)["OUT_OF_BAND"] = "true"
	if _, err := client.Ensure(ctx, input); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatal(err)
	}
	delete(runner.deployed["env"].(map[string]any), "OUT_OF_BAND")
	if _, err := client.SetEnvironment(ctx, input.Name, map[string]string{"NEW": "true"}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Ensure(ctx, input); err == nil {
		t.Fatal("accepted generation-1 retry after update")
	}
	data, err := os.ReadFile(filepath.Join(root, "state", input.Name, "instance.json"))
	if err != nil || strings.Contains(string(data), "createDigest") {
		t.Fatal(string(data), err)
	}
}

func TestEnsureRecoveryAndRetirement(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(map[bool]string{false: "interrupted", true: "created"}[existing], func(t *testing.T) {
			client, runner, _ := testClient(t)
			ctx := context.Background()
			input := CreateOptions{Name: "acme-app", Route: "acme.apps.example.com"}
			if !existing {
				runner.fail = "status"
			}
			_, err := client.Create(ctx, input)
			if existing && err != nil {
				t.Fatal(err)
			}
			if !existing {
				if err == nil {
					t.Fatal("expected interruption")
				}
				if _, err := client.Ensure(ctx, input); err == nil {
					t.Fatal("retried pending create")
				}
				runner.fail = ""
				runner.statusReady = true
				if err := client.RecoverPending(ctx, input.Name, runner.deployed["image"].(string)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := client.Ensure(ctx, input); err != nil {
				t.Fatal(err)
			}
			if _, err := client.Purge(ctx, input.Name); err != nil {
				t.Fatal(err)
			}
			if _, err := client.Ensure(ctx, input); err == nil {
				t.Fatal("reused retired name")
			}
		})
	}
}

func TestCreateDatabaseName(t *testing.T) {
	client, runner, _ := testClient(t)
	workflow := `workflow:
  steps:
    - id: database
      package: postgres
      config:
        mode: new-database
        database: template
`
	project, err := parseProject([]byte(sampleBundle + workflow))
	if err != nil {
		t.Fatal(err)
	}
	client.template = project
	input := CreateOptions{Name: "acme-app", Route: "acme.apps.example.com", DatabaseName: "acme_db"}
	if _, err := client.Ensure(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	step := runner.deployed["workflow"].(map[string]any)["steps"].([]any)[0].(map[string]any)
	if step["config"].(map[string]any)["database"] != "acme_db" {
		t.Fatal(step)
	}
	input.DatabaseName = "different_db"
	if _, err := client.Ensure(context.Background(), input); err == nil {
		t.Fatal("accepted changed database")
	}
	for _, value := range []string{"bad-name", "UPPER", strings.Repeat("a", 49)} {
		if err := setDatabaseName(project, value); err == nil {
			t.Fatal("accepted", value)
		}
	}
	if err := setDatabaseName(map[string]any{}, "valid"); err == nil {
		t.Fatal("accepted missing workflow")
	}
	step = project["workflow"].(map[string]any)["steps"].([]any)[0].(map[string]any)
	step["config"].(map[string]any)["mode"] = "existing"
	if err := setDatabaseName(project, "valid"); err == nil {
		t.Fatal("accepted wrong mode")
	}
}

type lifecycleRunner struct {
	*fakeRunner
	state string
}

func (r *lifecycleRunner) Run(ctx context.Context, args []string, dir string) (Result, error) {
	if args[0] == "start" || args[0] == "stop" || args[0] == "delete" {
		r.calls = append(r.calls, append([]string(nil), args...))
		if r.fail == args[0] {
			return Result{}, errors.New("connection interrupted")
		}
		r.state = map[string]string{"start": "running", "stop": "stopped", "delete": "deleted"}[args[0]]
		return Result{Stdout: `{}`}, nil
	}
	result, err := r.fakeRunner.Run(ctx, args, dir)
	if err == nil && args[0] == "status" && args[1] != "--json" && r.state != "" {
		var status map[string]any
		_ = json.Unmarshal([]byte(result.Stdout), &status)
		status["status"] = r.state
		data, _ := json.Marshal(status)
		result.Stdout = string(data)
	}
	return result, err
}

func TestRetainedLifecycleAndRecovery(t *testing.T) {
	client, fake, root := testClient(t)
	runner := &lifecycleRunner{fakeRunner: fake}
	client.runner = runner
	ctx := context.Background()
	input := CreateOptions{Name: "acme-app", Route: "acme.apps.example.com"}
	if _, err := client.Create(ctx, input); err != nil {
		t.Fatal(err)
	}
	for _, action := range []struct {
		name string
		run  func(context.Context, string) (Result, error)
	}{{"stop", client.Stop}, {"start", client.Start}, {"delete", client.Delete}} {
		if _, err := action.run(ctx, input.Name); err != nil {
			t.Fatal(action.name, err)
		}
		call := runner.calls[len(runner.calls)-2]
		if strings.Contains(strings.Join(call, " "), "--purge") {
			t.Fatal("retained action purged", call)
		}
		if _, err := os.Stat(filepath.Join(root, "state", input.Name, "instance.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := client.Ensure(ctx, input); err != nil {
			t.Fatal("lost create intent", err)
		}
	}
	runner.fail = "start"
	if _, err := client.Start(ctx, input.Name); err == nil {
		t.Fatal("expected interruption")
	}
	if _, err := client.Delete(ctx, input.Name); err == nil {
		t.Fatal("pending action was ignored")
	}
	runner.fail = ""
	runner.operation = map[string]any{"id": "new-op", "name": input.Name, "kind": "action", "action": "start", "status": "succeeded", "purge": true}
	if err := client.ConfirmLifecycle(ctx, input.Name, "new-op"); err == nil {
		t.Fatal("accepted purge receipt")
	}
	runner.operation["purge"] = false
	runner.operation["action"] = "stop"
	if err := client.ConfirmLifecycle(ctx, input.Name, "new-op"); err == nil {
		t.Fatal("accepted wrong action")
	}
	runner.operation["action"] = "start"
	if err := client.ConfirmLifecycle(ctx, input.Name, "new-op"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Purge(ctx, input.Name); err != nil {
		t.Fatal("cannot purge retained record", err)
	}
}

func TestUpgradeBundleAndRecovery(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "recovery"}[interrupted], func(t *testing.T) {
			client, runner, root := testClient(t)
			ctx := context.Background()
			input := CreateOptions{Name: "acme-app", Route: "acme.apps.example.com", Environment: map[string]string{"CUSTOMER_ID": "acme"}}
			if _, err := client.Create(ctx, input); err != nil {
				t.Fatal(err)
			}
			bundle := filepath.Join(root, "v2.hostlier")
			if err := os.WriteFile(bundle, []byte(strings.Replace(sampleBundle, "1.0.0", "2.0.0", 1)), 0600); err != nil {
				t.Fatal(err)
			}
			next, err := Open(Options{BundlePath: bundle, StateDirectory: client.state, Runner: runner})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := next.SetEnvironment(ctx, input.Name, map[string]string{"X": "y"}); err == nil {
				t.Fatal("ordinary mutation changed bundle")
			}
			runner.deployed["env"].(map[string]any)["DRIFT"] = "true"
			if _, err := next.Upgrade(ctx, input); err == nil {
				t.Fatal("upgrade overwrote drift")
			}
			delete(runner.deployed["env"].(map[string]any), "DRIFT")
			if interrupted {
				runner.fail = "update"
			}
			_, err = next.Upgrade(ctx, input)
			if interrupted {
				if err == nil {
					t.Fatal("expected interruption")
				}
				if _, err := next.Upgrade(ctx, input); err == nil {
					t.Fatal("retried pending upgrade")
				}
				// Simulate the accepted operation completing after the caller disconnects.
				runner.fail = ""
				project, err := next.createProject(input)
				if err != nil {
					t.Fatal(err)
				}
				image := "ghcr.io/acme/tool@sha256:" + strings.Repeat("b", 64)
				project["image"] = image
				project["source"].(map[string]any)["image"] = image
				if err := sdkproject.LowerStoredReferences(project, false); err != nil {
					t.Fatal(err)
				}
				runner.deployed = project
				runner.statusReady = true
				if err := client.RecoverPending(ctx, input.Name, image); err == nil {
					t.Fatal("old bundle recovered new upgrade")
				}
				if err := next.RecoverPending(ctx, input.Name, image); err != nil {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if runner.deployed["image"] != "ghcr.io/acme/tool@sha256:"+strings.Repeat("b", 64) {
				t.Fatal("upgrade did not deploy the target image", runner.deployed["image"])
			}
			if _, err := next.SetEnvironment(ctx, input.Name, map[string]string{"NEW": "true"}); err != nil {
				t.Fatal(err)
			}
			if _, err := client.SetCompute(ctx, input.Name, Compute{CPU: "1", Memory: "1Gi"}); err == nil {
				t.Fatal("old client changed upgraded instance")
			}
		})
	}
}

type inventoryRunner struct {
	calls    int
	response string
}

func (r *inventoryRunner) Run(_ context.Context, args []string, _ string) (Result, error) {
	r.calls++
	if len(args) != 2 || args[0] != "status" || args[1] != "--json" {
		return Result{}, errors.New("unexpected individual poll")
	}
	return Result{Stdout: r.response}, nil
}
func TestInventoryBatchUsesSingleRequest(t *testing.T) {
	runner := &inventoryRunner{response: `{"generation":42,"hostname":"host","applications":[{"name":"one","status":"running","url":"https://one.example.com","spec":{"name":"one"}},{"name":"two","status":"stopped"}],"operations":[{"id":"op","kind":"action","name":"two","action":"stop","status":"succeeded"}]}`}
	client := &Client{runner: runner}
	inventory, err := client.Inventory(context.Background())
	if err != nil || inventory.Generation != 42 || inventory.Operations[0].Action != "stop" {
		t.Fatal(inventory, err)
	}
	runner.calls = 0
	batch, err := client.GetBatch(context.Background(), []string{"one", "two", "missing", "one"})
	if err != nil || len(batch) != 2 || batch["two"].Status != "stopped" || runner.calls != 1 {
		t.Fatal(batch, runner.calls, err)
	}
	if _, err := client.GetBatch(context.Background(), []string{"../invalid"}); err == nil || runner.calls != 1 {
		t.Fatal("invalid name was polled", err)
	}
	if empty, err := client.GetBatch(context.Background(), nil); err != nil || len(empty) != 0 || runner.calls != 1 {
		t.Fatal(empty, err)
	}
	runner.response = `{"applications":[]}`
	if _, err := client.Inventory(context.Background()); err == nil {
		t.Fatal("accepted malformed inventory")
	}
}

func TestRecoveryRequiresSameSecretBindings(t *testing.T) {
	client, _, _ := testClient(t)
	want, err := client.createProject(CreateOptions{Name: "acme-app", Route: "acme.apps.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	actual, err := clone(want)
	if err != nil {
		t.Fatal(err)
	}
	image := "ghcr.io/acme/tool@sha256:" + strings.Repeat("a", 64)
	actual["image"] = image
	actual["source"].(map[string]any)["image"] = image
	if err := sdkproject.LowerStoredReferences(actual, false); err != nil {
		t.Fatal(err)
	}
	if !matchesPending(want, actual, image) {
		t.Fatal("controller-normalized binding did not match")
	}
	actual["secrets"].(map[string]any)["API_KEY"] = "other-key"
	if matchesPending(want, actual, image) {
		t.Fatal("accepted different secret binding")
	}
	if want["secrets"].(map[string]any)["API_KEY"] != "secret://vendor-key" {
		t.Fatal("mutated retained intent")
	}
}

func TestConfirmLifecycleRejectsOldReceipt(t *testing.T) {
	client, fake, _ := testClient(t)
	runner := &lifecycleRunner{fakeRunner: fake}
	client.runner = runner
	ctx := context.Background()
	input := CreateOptions{Name: "acme-app", Route: "acme.apps.example.com"}
	if _, err := client.Create(ctx, input); err != nil {
		t.Fatal(err)
	}
	runner.operation = map[string]any{"id": "old-op", "name": input.Name, "kind": "action", "action": "delete", "status": "succeeded", "purge": false}
	runner.fail = "delete"
	if _, err := client.Delete(ctx, input.Name); err == nil {
		t.Fatal("expected interruption")
	}
	runner.fail = ""
	if err := client.ConfirmLifecycle(ctx, input.Name, "old-op"); err == nil {
		t.Fatal("accepted operation predating pending intent")
	}
	runner.operation["id"] = "new-op"
	if err := client.ConfirmLifecycle(ctx, input.Name, "new-op"); err != nil {
		t.Fatal(err)
	}
}

func TestStandaloneCronReadinessUsesScheduleStatus(t *testing.T) {
	status := ApplicationStatus{Name: "report", Status: "paused", Spec: map[string]any{"kind": "cron"}}
	if !status.Ready() {
		t.Fatal("a registered schedule should be ready even while paused")
	}
	status.CronReconcilePending = true
	if status.Ready() {
		t.Fatal("pending cron reconciliation reported readiness")
	}
}

func TestConfirmedSpecValidatesWorkflowCronDigest(t *testing.T) {
	wf := map[string]any{"package": "billing-sync", "digest": strings.Repeat("a", 64)}
	spec := map[string]any{"kind": "cron", "name": "customer-sync", "source": map[string]any{"workflow": wf}}
	if _, err := confirmedSpec(ApplicationStatus{Name: "customer-sync", Spec: spec}); err != nil {
		t.Fatalf("confirmedSpec rejected pinned workflow cron: %v", err)
	}
	wf["digest"] = "not-a-digest"
	if _, err := confirmedSpec(ApplicationStatus{Name: "customer-sync", Spec: spec}); err == nil {
		t.Fatal("confirmedSpec accepted invalid workflow digest")
	}
}
