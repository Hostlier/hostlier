package controller

import (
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
	"sync/atomic"
	"testing"
	"time"

	"hostlier/internal/model"
	"hostlier/internal/packageexec"
	"hostlier/internal/workflowrun"
	"hostlier/pkg/workflowkit"
)

type workflowCronTestRuntime struct {
	serviceCronTestRuntime
	program *workflowkit.Program
}

func (r *workflowCronTestRuntime) ExecuteWorkflow(ctx context.Context, _ model.WorkflowExecution, input io.Reader, output io.Writer) error {
	return r.program.Serve(ctx, input, output)
}

func (r *workflowCronTestRuntime) CleanupWorkflow(context.Context, model.WorkflowExecution) error {
	return nil
}

// buildDummyLinuxELF produces a minimal valid Linux static executable for package installation tests.
func buildDummyLinuxELF(t *testing.T) []byte {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte("package main\nfunc main(){}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "wf")
	cmd := exec.Command("go", "build", "-trimpath", "-o", out, src)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build linux elf: %v %s", err, output)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestWorkflowBackedStandaloneAndServiceCron(t *testing.T) {
	program, err := workflowkit.BuildWorkflow(workflowkit.Definition{
		Name: "api-sync", Version: "v1",
		Activities: map[string]workflowkit.Activity{
			"call-api": {
				ResumeSafe: true,
				Run: func(_ *workflowkit.ActivityContext, input json.RawMessage) (any, error) {
					return map[string]any{"ok": true, "input": json.RawMessage(input)}, nil
				},
			},
		},
		Run: func(ctx *workflowkit.Context, input json.RawMessage) (any, error) {
			return workflowkit.Execute[json.RawMessage, map[string]any](ctx, "call-api", "call-api", input)
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	rt := &workflowCronTestRuntime{program: program}
	var nowUnix atomic.Int64
	nowUnix.Store(time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC).UnixMilli())
	clock := func() time.Time { return time.UnixMilli(nowUnix.Load()).UTC() }
	stateDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := newTestController(t, stateDir, rt, clock)
	defer closeController(t, c)

	binary := buildDummyLinuxELF(t)
	sum := sha256.Sum256(binary)
	installed, err := c.packageRunner().InstallVerified(packageexec.InstallRequest{
		Name:   "api-sync",
		Digest: hex.EncodeToString(sum[:]),
		Size:   int64(len(binary)),
		Source: packageexec.Source{Version: "local"},
	}, binary)
	if err != nil {
		t.Fatal(err)
	}

	request := func(method, path string, body any, want int) map[string]any {
		t.Helper()
		status, result := call(t, c, true, method, path, body, "")
		if status != want {
			t.Fatalf("%s %s returned %d, want %d: %v", method, path, status, want, result)
		}
		return result
	}
	apply := func(plan map[string]any) map[string]any {
		t.Helper()
		accepted := request("POST", "/v1/plans/"+plan["id"].(string)+"/apply", map[string]any{
			"fingerprint": plan["fingerprint"], "approved": true, "requestId": plan["id"],
		}, 200)
		op := wait(t, c, accepted["operationId"].(string))
		if op["status"] != "succeeded" {
			t.Fatalf("operation failed: %+v", op)
		}
		return op
	}

	// 1. Standalone workflow cron: plan pins package digest and deploys without K3s CronJob.
	standalone := model.Project{
		Version:  2,
		Kind:     model.CronKind,
		Name:     "hourly-sync",
		Schedule: "0 * * * *",
		TimeZone: "Etc/UTC",
		Source: &model.Source{
			Workflow: &model.CronWorkflow{
				Package:        "api-sync",
				Input:          map[string]any{"mode": "incremental"},
				TimeoutSeconds: 300,
			},
		},
	}
	plan := request("POST", "/v1/plans", map[string]any{"spec": standalone}, 200)
	changes := plan["changes"].(map[string]any)
	wfPlan := changes["workflow"].(map[string]any)
	if wfPlan["package"] != "api-sync" || wfPlan["digest"] != installed.Digest {
		t.Fatalf("plan did not pin workflow digest: %+v", wfPlan)
	}
	apply(plan)

	status := request("GET", "/v1/apps/hourly-sync/cron", nil, 200)
	if status["status"] != "scheduled" {
		t.Fatalf("expected scheduled status, got %+v", status)
	}
	wfInfo := status["workflow"].(map[string]any)
	if wfInfo["package"] != "api-sync" || wfInfo["digest"] != installed.Digest {
		t.Fatalf("unexpected cron status workflow: %+v", wfInfo)
	}

	// Trigger a scheduled tick at 11:00 UTC.
	due := time.Date(2026, 11, 30, 11, 0, 1, 0, time.UTC)
	nowUnix.Store(due.UnixMilli())
	c.tickWorkflowCrons(due)

	// Wait for the triggered workflow run to finish.
	var runID string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		history := request("GET", "/v1/apps/hourly-sync/cron/runs", nil, 200)
		runs := history["runs"].([]any)
		if len(runs) == 1 {
			first := runs[0].(map[string]any)
			runID = first["id"].(string)
			if first["status"] == "succeeded" && first["trigger"] == "scheduled" {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if runID == "" {
		t.Fatal("scheduled workflow cron did not launch a run")
	}
	run, err := c.store.GetWorkflowRun(runID)
	if err != nil || run.Status != "succeeded" {
		t.Fatalf("expected succeeded durable workflow run %s, got %+v %v", runID, run, err)
	}

	// Manual run-now, pause, resume, and delete.
	rev := status["revision"].(string)
	accepted := request("POST", "/v1/apps/hourly-sync/cron/action", map[string]any{"action": "run", "revision": rev}, 200)
	op := wait(t, c, accepted["operationId"].(string))
	if op["status"] != "succeeded" || op["runId"] == "" {
		t.Fatalf("manual workflow cron run failed: %+v", op)
	}
	accepted = request("POST", "/v1/apps/hourly-sync/cron/action", map[string]any{"action": "pause", "revision": rev}, 200)
	wait(t, c, accepted["operationId"].(string))
	if got := request("GET", "/v1/apps/hourly-sync/cron", nil, 200)["status"]; got != "paused" {
		t.Fatalf("expected paused, got %v", got)
	}
	// Cron logs clearly direct users to durable workflow history.
	errResp := request("GET", "/v1/apps/hourly-sync/cron/runs/"+runID+"/logs", nil, 400)
	errJSON, _ := json.Marshal(errResp)
	if !strings.Contains(string(errJSON), "WORKFLOW_LOGS") {
		t.Fatalf("expected WORKFLOW_LOGS error, got %+v", errResp)
	}
	accepted = request("POST", "/v1/apps/hourly-sync/cron/action", map[string]any{"action": "delete", "revision": rev}, 200)
	wait(t, c, accepted["operationId"].(string))
	if _, err := c.store.GetWorkflowSchedule("hourly-sync"); err != workflowrun.ErrNotFound {
		t.Fatalf("expected deleted schedule, got %v", err)
	}

	// 2. Service with BOTH a container cron job AND a workflow cron job.
	svc := project()
	svc.Cron = map[string]model.CronSchedule{
		"container-job": {Schedule: "@daily", Command: []string{"/app/report"}},
		"wf-job": {
			Schedule: "*/15 * * * *",
			TimeZone: "Etc/UTC",
			Workflow: &model.CronWorkflow{Package: "api-sync", Input: map[string]any{"from": "service"}},
		},
	}
	svcPlan := request("POST", "/v1/plans", map[string]any{"spec": svc}, 200)
	apply(svcPlan)

	if _, ok := rt.jobs[svc.Name+"/container-job"]; !ok {
		t.Fatal("container cron job was not reconciled in runtime")
	}
	if _, ok := rt.jobs[svc.Name+"/wf-job"]; ok {
		t.Fatal("workflow cron job should not be created as a K3s container CronJob")
	}
	wfJobStatus := request("GET", "/v1/apps/"+svc.Name+"/cron/jobs/wf-job", nil, 200)
	if wfJobStatus["status"] != "scheduled" {
		t.Fatalf("expected scheduled service workflow cron, got %+v", wfJobStatus)
	}

	// Deleting the service cleans up its workflow cron schedules too.
	delOp := request("POST", "/v1/apps/"+svc.Name+"/action", map[string]any{"action": "delete"}, 200)
	wait(t, c, delOp["operationId"].(string))
	if _, err := c.store.GetWorkflowSchedule(svc.Name + "/wf-job"); err != workflowrun.ErrNotFound {
		t.Fatalf("expected service delete to clean up workflow cron schedule, got %v", err)
	}
}

// TestWorkflowCronSchedulerParksWhenIdleAndComputesNextWake verifies the scheduler avoids idle polling and sleeps until the earliest due schedule.
func TestWorkflowCronSchedulerParksWhenIdleAndComputesNextWake(t *testing.T) {
	base := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	clock := newTestClock(base)
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, clock.Now)
	defer closeController(t, c)

	if wait, armed := c.tickWorkflowCrons(base); armed || wait != 0 {
		t.Fatalf("expected parked scheduler with no schedules, got wait=%v armed=%v", wait, armed)
	}

	soon := workflowrun.Schedule{
		Target:    "soon",
		App:       "soon",
		Driver:    "http",
		Schedule:  "0 * * * *",
		TimeZone:  "Etc/UTC",
		NextRunAt: base.Add(15 * time.Second).UnixMilli(),
	}
	if err := c.store.SaveWorkflowSchedule(soon); err != nil {
		t.Fatal(err)
	}
	if wait, armed := c.tickWorkflowCrons(base); !armed || wait != 15*time.Second {
		t.Fatalf("expected 15s wait for upcoming schedule, got wait=%v armed=%v", wait, armed)
	}

	soon.NextRunAt = base.Add(10 * time.Minute).UnixMilli()
	if err := c.store.SaveWorkflowSchedule(soon); err != nil {
		t.Fatal(err)
	}
	if wait, armed := c.tickWorkflowCrons(base); !armed || wait != workflowCronMaxSleep {
		t.Fatalf("expected wait capped at %v, got wait=%v armed=%v", workflowCronMaxSleep, wait, armed)
	}

	soon.Paused = true
	if err := c.store.SaveWorkflowSchedule(soon); err != nil {
		t.Fatal(err)
	}
	if wait, armed := c.tickWorkflowCrons(base); armed || wait != 0 {
		t.Fatalf("expected parked scheduler when all schedules are paused, got wait=%v armed=%v", wait, armed)
	}
}
