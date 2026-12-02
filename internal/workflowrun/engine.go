package workflowrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"sync"
	"time"

	"hostlier/internal/config"
)

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
var digestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
var idPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,99}$`)

// Engine bounds active pods and owns all workflow transitions independently of deployment locks.
type Engine struct {
	mu       sync.Mutex
	journal  Journal
	executor Executor
	infra    InfraExecutor
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	active   map[string]context.CancelFunc
	cleaning map[string]bool
	waiters  map[string][]chan Run
	limit    int
	wake     chan struct{}
}

// New recovers interrupted leases before admitting any replacement pod.
func New(ctx context.Context, journal Journal, executor Executor, concurrency int) (*Engine, error) {
	// A bounded executor prevents user code from consuming unbounded controller capacity.
	if concurrency < 1 || concurrency > 32 {
		return nil, errors.New("workflow concurrency must be between 1 and 32")
	}
	ctx, cancel := context.WithCancel(ctx)
	e := &Engine{journal: journal, executor: executor, ctx: ctx, cancel: cancel, active: map[string]context.CancelFunc{}, cleaning: map[string]bool{}, waiters: map[string][]chan Run{}, limit: concurrency, wake: make(chan struct{}, 1)}
	// Recovery persists cleanup intent before an old pod can be replaced.
	if err := e.recover(); err != nil {
		cancel()
		return nil, err
	}
	e.wg.Add(1)
	go e.schedule()
	return e, nil
}

// Close stops private transports, waits for pod cleanup and leaves resumable state durable.
func (e *Engine) Close() {
	e.cancel()
	e.wg.Wait()
}

// Get returns the current durable receipt.
func (e *Engine) Get(id string) (Run, error) { return e.journal.GetWorkflowRun(id) }

// List returns bounded metadata; full histories are read separately.
func (e *Engine) List() ([]Run, error) { return e.journal.WorkflowRuns("", false, 1000) }

// History reads one immutable page suitable for streaming into a private JSONL file.
func (e *Engine) History(id string, after int64) ([]Event, error) {
	run, err := e.Get(id)
	// Read the driver before selecting a bounded history page.
	if err != nil {
		return nil, err
	}
	return HistoryPage(e.journal, run, after)
}

// Start accepts one immutable actor-scoped intent, returning the same receipt on retries.
func (e *Engine) Start(ctx context.Context, owner string, request Start) (Run, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	// Validate before inspecting or copying administrator-installed executable bytes.
	if err := validateStart(&request); err != nil {
		return Run{}, err
	}
	digest := sha256.Sum256([]byte(owner + "\x00" + request.RequestID))
	id := hex.EncodeToString(digest[:])
	prior, err := e.journal.GetWorkflowRun(id)
	// A retry cannot replace the input or binary of an already accepted execution.
	if err == nil {
		left, _ := json.Marshal(prior.Request)
		right, _ := json.Marshal(request)
		// Canonical JSON comparison includes explicit execution limits.
		if prior.ExecutionKind() != Application || !sameJSON(left, right) {
			return Run{}, ErrConflict
		}
		return prior, nil
	}
	// Storage failure must never be mistaken for a missing execution identity.
	if !errors.Is(err, ErrNotFound) {
		return Run{}, err
	}
	return e.create(ctx, owner, id, request)
}

// validateStart confines resources and executable identity before admission.
func validateStart(request *Start) error {
	// All executable selection is by installed name and exact digest, never a path.
	if !namePattern.MatchString(request.Package) || !digestPattern.MatchString(request.Digest) || !idPattern.MatchString(request.RequestID) {
		return errors.New("workflow requires a request ID, installed package and SHA-256 digest")
	}
	// Inputs and checkpoints share a deliberately small JSON contract.
	if !validData(request.Input) {
		return errors.New("workflow input must be JSON smaller than 64 KiB")
	}
	// Resource defaults are explicit in the accepted intent and history.
	if request.CPU == "" {
		request.CPU = "0.5"
	}
	// Memory defaults are retained alongside the approved CPU limit.
	if request.Memory == "" {
		request.Memory = "256Mi"
	}
	// Every pod gets a finite default deadline.
	if request.Timeout == 0 {
		request.Timeout = 3600
	}
	// A finite pod deadline is required even if the controller disappears.
	if request.Timeout < 1 || request.Timeout > 86400 {
		return errors.New("workflow timeout must be between 1 and 86400 seconds")
	}
	if err := ValidateInfraScope(request.Infra); err != nil {
		return err
	}
	return validateResources(*request)
}

// validateResources rejects unschedulable limits before accepting a durable execution.
func validateResources(request Start) error {
	cpu, err := strconv.ParseFloat(request.CPU, 64)
	// Match Hostlier's numeric CPU convention and retain an explicit finite ceiling.
	if err != nil || !(cpu > 0 && cpu <= 64) {
		return errors.New("workflow CPU must be greater than zero and at most 64")
	}
	memory, err := config.ParseMemory(request.Memory)
	// Reject invalid or excessive memory before accepting work.
	if err != nil || memory < 16<<20 || memory > 64<<30 {
		return errors.New("workflow memory must be between 16Mi and 64Gi")
	}
	return nil
}

// create pins code before publishing the run, releasing it if admission fails.
func (e *Engine) create(ctx context.Context, owner, id string, request Start) (Run, error) {
	active, err := e.journal.WorkflowRuns(Application, true, 1000)
	// Bound accepted work as well as concurrently executing pods.
	if err != nil || len(active) >= 1000 {
		return Run{}, errors.New("workflow queue unavailable or full")
	}
	now := time.Now().UnixMilli()
	run := Run{ID: id, Owner: owner, Request: request, Status: "queued", CreatedAt: now, UpdatedAt: now}
	// Preparation only snapshots bytes; it cannot run user code on the controller.
	if err := e.executor.Prepare(ctx, run); err != nil {
		return Run{}, err
	}
	data, _ := json.Marshal(request)
	// A durable receipt must precede scheduling any pod.
	if err := e.commit(&run, nil, event("accepted", nil, data)); err != nil {
		_ = e.executor.Release(run)
		return Run{}, err
	}
	e.notify()
	return run, nil
}

// commit timestamps a transition and relies on the journal's revision fence.
func (e *Engine) commit(run *Run, step *Step, item Event) error {
	return Commit(e.journal, run, step, item)
}

// notify wakes the scheduler without accumulating redundant signals.
func (e *Engine) notify() {
	// At most one outstanding wakeup is needed because the database owns the queue.
	select {
	case e.wake <- struct{}{}: // Wake an idle scheduler.
	default: // An existing wakeup already covers this durable transition.
	}
}

// recover fences previous processes and preserves uncertainty for non-resumable effects.
func (e *Engine) recover() error {
	runs, err := e.journal.WorkflowRuns(Application, true, 1000)
	// Failed recovery must prevent admission of new work.
	if err != nil {
		return err
	}
	// An old running pod must be deleted before any workflow replay.
	for _, run := range runs {
		// Queued runs and pending cleanup already have safe durable states.
		if run.Status != "running" {
			continue
		}
		// Record recovery before any replacement pod is allowed to execute.
		if _, err := e.recoverRun(run); err != nil {
			return err
		}
	}
	return nil
}

// recoverRun also repairs an inactive lease after temporary database failure during finalization.
func (e *Engine) recoverRun(run Run) (Run, error) {
	outcome, err := e.interruptedOutcome(run)
	// Missing activity receipts cannot authorize automatic repetition.
	if err != nil {
		return run, err
	}
	run.Status, run.Outcome, run.Code = "cleanup", outcome, "WORKFLOW_INTERRUPTED"
	err = e.commit(&run, nil, event("interrupted", nil, nil))
	return run, err
}

// interruptedOutcome permits automatic recovery only before effects or after explicit resumability.
func (e *Engine) interruptedOutcome(run Run) (string, error) {
	// Deterministic orchestration can replay before the first activity.
	if run.Steps == 0 {
		return "queued", nil
	}
	step, err := e.journal.WorkflowStep(run.ID, run.Steps-1)
	// Lost or corrupt receipts must not fabricate a safe retry.
	if err != nil || step == nil {
		return "blocked", err
	}
	// Recorded success is reused; an incomplete activity must explicitly permit resumption.
	if step.CanResume() {
		return "queued", nil
	}
	return "blocked", nil
}

// Change accepts an explicit resume or cancellation while fencing active checkpoint writers.
func (e *Engine) Change(id, action string) (Run, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	run, err := e.Get(id)
	// Unknown executions cannot be created through lifecycle actions.
	if err != nil {
		return run, err
	}
	// Only the application driver can change pod execution authority.
	if run.ExecutionKind() != Application {
		return run, errors.New("deployment workflows require approved inspection and reconciliation")
	}
	// Resume must preserve prior side-effect ownership and original code.
	if action == "resume" {
		return e.resume(run)
	}
	// Cancellation is idempotent after successful resource cleanup.
	if action != "cancel" {
		return run, errors.New("unsupported workflow action")
	}
	// Repeated cancellation returns the retained terminal receipt.
	if run.Status == "cancelled" {
		return run, nil
	}
	// Completed success cannot be rewritten as cancellation.
	if run.Status == "succeeded" {
		return run, errors.New("workflow already completed")
	}
	run.Status, run.Outcome = "cleanup", "cancelled"
	run.ReadyAt, run.WakeAt = 0, 0
	// Commit revocation before interrupting the old transport.
	if err := e.commit(&run, nil, event("cancel-requested", nil, nil)); err != nil {
		return run, err
	}
	// The active attempt's context cancellation closes the private stream.
	if cancel := e.active[id]; cancel != nil {
		cancel()
	}
	e.notify()
	return run, nil
}

// resume deliberately grants another attempt only when authored activity semantics permit it.
func (e *Engine) resume(run Run) (Run, error) {
	// Cleanup must finish before the same resource identity can run again.
	if run.Status != "failed" && run.Status != "blocked" {
		return run, errors.New("only failed or blocked workflows can resume")
	}
	outcome, err := e.interruptedOutcome(run)
	// Operator approval cannot make a non-idempotent external effect safe to repeat.
	if err != nil || outcome != "queued" {
		return run, errors.New("activity does not declare safe checkpoint resumption")
	}
	run.Status, run.Outcome, run.Code = "queued", "", ""
	run.Recoveries, run.ReadyAt = 0, 0
	err = e.commit(&run, nil, event("resumed", nil, nil))
	e.notify()
	return run, err
}
