package workflowrun_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hostlier/internal/store"
	"hostlier/internal/workflowrun"
	"hostlier/pkg/workflowkit"
)

type countingInfraExecutor struct {
	calls atomic.Int32
}

func (c *countingInfraExecutor) ExecuteInfraOp(_ context.Context, _ workflowrun.Run, op, target string, _ map[string]any) (json.RawMessage, error) {
	c.calls.Add(1)
	switch op {
	case "backup-app-database":
		return json.Marshal(workflowkit.BackupReceipt{
			BackupID:         "bkp-001",
			Name:             target + "-db",
			Type:             "postgres",
			Size:             4096,
			OwnerApplication: target,
		})
	case "app-status":
		return json.Marshal(workflowkit.AppStatusReceipt{
			Name:     target,
			Status:   "running",
			Swarm:    "billing",
			Replicas: 2,
		})
	default:
		return nil, errors.New("unexpected op: " + op)
	}
}

type programExecutor struct {
	program *workflowkit.Program
}

func (p *programExecutor) Prepare(context.Context, workflowrun.Run) error { return nil }
func (p *programExecutor) Execute(ctx context.Context, _ workflowrun.Run, input io.Reader, output io.Writer) error {
	return p.program.Serve(ctx, input, output)
}
func (p *programExecutor) Cleanup(context.Context, workflowrun.Run) error { return nil }
func (p *programExecutor) Release(workflowrun.Run) error                  { return nil }

func waitRunTerminal(t *testing.T, eng *workflowrun.Engine, id string) workflowrun.Run {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r, err := eng.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if r.Status == "succeeded" || r.Status == "failed" || r.Status == "cancelled" {
			return r
		}
		time.Sleep(10 * time.Millisecond)
	}
	r, _ := eng.Get(id)
	t.Fatalf("workflow run %s timed out in state: %+v (calls=%d)", id, r, 0)
	return workflowrun.Run{}
}

// TestWorkflowInfraOpsAndDeterministicReplay verifies that reusable infrastructure operations
// execute through the controller hook, persist receipts in SQLite history, and replay on restart without re-executing.
func TestWorkflowInfraOpsAndDeterministicReplay(t *testing.T) {
	act, err := workflowkit.BuildActivity(workflowkit.Activity{
		ResumeSafe: true,
		Run: func(_ *workflowkit.ActivityContext, input json.RawMessage) (any, error) {
			return map[string]any{"verified": true, "input": string(input)}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	prog, err := workflowkit.BuildWorkflow(workflowkit.Definition{
		Name:       "nightly-maintenance",
		Version:    "v1",
		Activities: map[string]workflowkit.Activity{"verify-backup": act},
		Run: func(ctx *workflowkit.Context, _ json.RawMessage) (any, error) {
			status, err := workflowkit.AppStatus(ctx, "check-status", "invoicer")
			if err != nil {
				return nil, err
			}
			bkp, err := workflowkit.BackupAppDatabase(ctx, "snap-db", "invoicer", "db")
			if err != nil {
				return nil, err
			}
			// Durably yield to force a second worker attempt and prove infra ops replay from history.
			if err := workflowkit.Sleep(ctx, "brief-pause", 25*time.Millisecond); err != nil {
				return nil, err
			}
			if _, err := workflowkit.Execute[workflowkit.BackupReceipt, map[string]any](ctx, "verify", "verify-backup", bkp); err != nil {
				return nil, err
			}
			return map[string]any{"status": status.Status, "backupId": bkp.BackupID, "verified": true}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	journal, err := store.Open(filepath.Join(t.TempDir(), "state"), &map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()

	infra := &countingInfraExecutor{}
	eng, err := workflowrun.New(context.Background(), journal, &programExecutor{program: prog}, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	eng.SetInfraExecutor(infra)

	run, err := eng.Start(context.Background(), "owner-1", workflowrun.Start{
		RequestID: "req-infra-1",
		Package:   "nightly-maintenance",
		Digest:    strings.Repeat("a", 64),
		Input:     json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	// On Attempt 2 after durable Sleep, both completed infra ops MUST replay from SQLite history without re-executing!
	done := waitRunTerminal(t, eng, run.ID)
	if done.Status != "succeeded" || done.Attempt < 2 {
		t.Fatalf("expected succeeded multi-attempt run, got %+v", done)
	}
	if infra.calls.Load() != 2 {
		t.Fatalf("infra ops re-executed on replay! calls=%d want 2", infra.calls.Load())
	}
	var result map[string]any
	if err = json.Unmarshal(done.Result, &result); err != nil || result["backupId"] != "bkp-001" || result["verified"] != true {
		t.Fatalf("unexpected final workflow output: %s", string(done.Result))
	}
}

// TestWorkflowInfraOpInterruptedReconcile verifies that an interrupted mutating infra-op blocks
// until an operator explicitly reconciles it ("complete" or "retry"), while read-only infra ops
// are marked safe to resume automatically.
func TestWorkflowInfraOpInterruptedReconcile(t *testing.T) {
	if !workflowrun.InfraOpReadOnly("app-status") || !workflowrun.InfraOpReadOnly("resource-status") {
		t.Fatal("read-only infra ops should report InfraOpReadOnly=true")
	}
	if workflowrun.InfraOpReadOnly("app-action") || workflowrun.InfraOpReadOnly("scale-app") || workflowrun.InfraOpReadOnly("backup-database") {
		t.Fatal("mutating infra ops must not be marked read-only")
	}
	if err := workflowrun.ValidateInfraScope(&workflowrun.InfraScope{Operations: []string{"app-action"}, Apps: []string{"api"}}); err != nil {
		t.Fatalf("expected valid infra scope, got %v", err)
	}
	if err := workflowrun.ValidateInfraScope(&workflowrun.InfraScope{Operations: []string{"app-action"}}); err == nil {
		t.Fatal("expected error when app-targeted op has no explicit apps")
	}
	if workflowrun.InfraScopeAllows(nil, "app-status", "api") {
		t.Fatal("nil infra scope must default-deny")
	}

	prog, err := workflowkit.BuildWorkflow(workflowkit.Definition{
		Name:    "reconcile-test",
		Version: "v1",
		Run: func(ctx *workflowkit.Context, _ json.RawMessage) (any, error) {
			bkp, err := workflowkit.BackupAppDatabase(ctx, "snap-db", "invoicer", "db")
			if err != nil {
				return nil, err
			}
			return map[string]any{"backupId": bkp.BackupID}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Case 1: Reconcile with "complete" replays the operator-supplied output without re-executing.
	journal1, err := store.Open(filepath.Join(t.TempDir(), "state1"), &map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	defer journal1.Close()

	infra1 := &countingInfraExecutor{}
	eng1, err := workflowrun.New(context.Background(), journal1, &programExecutor{program: prog}, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer eng1.Close()
	eng1.SetInfraExecutor(infra1)

	inputBytes, _ := json.Marshal(workflowkit.InfraRequest{Target: "invoicer", Params: map[string]any{"dependency": "db"}})
	blockedRun := workflowrun.Run{
		ID:     strings.Repeat("1", 64),
		Owner:  "owner-1",
		Status: "blocked",
		Steps:  1,
		Request: workflowrun.Start{
			RequestID: "req-rec-1",
			Package:   "reconcile-test",
			Digest:    strings.Repeat("a", 64),
			Input:     json.RawMessage(`{}`),
			Timeout:   60,
		},
	}
	interruptedStep := &workflowrun.Step{
		Index:    0,
		ID:       "snap-db",
		Name:     "infra:backup-app-database",
		Input:    inputBytes,
		Status:   "running",
		Recovery: workflowrun.ManualRecovery,
		Attempt:  1,
	}
	if err := journal1.CommitWorkflow(&blockedRun, interruptedStep, workflowrun.Event{Kind: "interrupted"}); err != nil {
		t.Fatal(err)
	}

	// Plain resume must refuse to blindly replay an interrupted mutating infra-op.
	if _, err := eng1.Change(blockedRun.ID, "resume"); err == nil {
		t.Fatal("ordinary resume must reject blocked mutating infra-op")
	}
	// Reconciling as "complete" supplies the verified output and lets the workflow finish without re-calling infra.
	if _, err := eng1.ReconcileStep(blockedRun.ID, workflowrun.ReconcileStepRequest{
		StepID:   "snap-db",
		Decision: "complete",
		Output:   json.RawMessage(`{"backupId":"bkp-verified","name":"invoicer-db","type":"postgres","size":512}`),
	}); err != nil {
		t.Fatalf("ReconcileStep complete failed: %v", err)
	}
	done1 := waitRunTerminal(t, eng1, blockedRun.ID)
	if done1.Status != "succeeded" {
		t.Fatalf("expected succeeded after reconcile complete, got %+v", done1)
	}
	if infra1.calls.Load() != 0 {
		t.Fatalf("expected 0 infra re-executions on complete reconciliation, got %d", infra1.calls.Load())
	}
	if !strings.Contains(string(done1.Result), "bkp-verified") {
		t.Fatalf("unexpected result: %s", string(done1.Result))
	}

	// Case 2: Reconcile with "retry" permits one explicit re-execution and succeeds.
	journal2, err := store.Open(filepath.Join(t.TempDir(), "state2"), &map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	defer journal2.Close()

	infra2 := &countingInfraExecutor{}
	eng2, err := workflowrun.New(context.Background(), journal2, &programExecutor{program: prog}, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer eng2.Close()
	eng2.SetInfraExecutor(infra2)

	blockedRun2 := blockedRun
	blockedRun2.ID = strings.Repeat("2", 64)
	blockedRun2.Revision = 0
	interruptedStep2 := *interruptedStep
	if err := journal2.CommitWorkflow(&blockedRun2, &interruptedStep2, workflowrun.Event{Kind: "interrupted"}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng2.ReconcileStep(blockedRun2.ID, workflowrun.ReconcileStepRequest{
		StepID:   "snap-db",
		Decision: "retry",
	}); err != nil {
		t.Fatalf("ReconcileStep retry failed: %v", err)
	}
	done2 := waitRunTerminal(t, eng2, blockedRun2.ID)
	if done2.Status != "succeeded" {
		t.Fatalf("expected succeeded after reconcile retry, got %+v", done2)
	}
	if infra2.calls.Load() != 1 {
		t.Fatalf("expected exactly 1 infra execution on retry reconciliation, got %d", infra2.calls.Load())
	}
	if !strings.Contains(string(done2.Result), "bkp-001") {
		t.Fatalf("unexpected retry result: %s", string(done2.Result))
	}
}
