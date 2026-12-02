package workflowrun

import (
	"context"
	"errors"
	"os"
	"time"

	"hostlier/pkg/workflowkit"
)

// schedule keeps only bounded running attempts in memory; durable queue state survives shutdown.
func (e *Engine) schedule() {
	defer e.wg.Done()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	// Immediate dispatch also handles work recovered at controller startup.
	for {
		e.dispatch()
		// Idle scheduling holds no pod, database transaction or deployment execution lock.
		select {
		case <-e.ctx.Done(): // Stop admission before waiting for active workers.
			return
		case <-ticker.C: // Retry resource cleanup and recover missed notifications.
		case <-e.wake: // Respond promptly to new durable work.
		}
	}
}

// cleanupLimit bounds concurrent post-attempt resource deletions independently of active pod slots.
func (e *Engine) cleanupLimit() int {
	// Allow multiple finished namespaces to reap in parallel without starving pod execution slots.
	if n := e.limit * 4; n > 16 {
		return n
	}
	return 16
}

// dispatch claims queue entries while holding only the workflow scheduler mutex.
func (e *Engine) dispatch() {
	e.mu.Lock()
	defer e.mu.Unlock()
	// Shutdown cannot race new WaitGroup admissions.
	if e.ctx.Err() != nil {
		return
	}
	runs, err := e.journal.WorkflowRuns(Application, true, 1000)
	// A failed queue read cannot authorize speculative execution.
	if err != nil {
		return
	}
	// Admit active executions and background cleanups under separate bounded capacities.
	for _, run := range runs {
		// An existing execution or cleanup worker already owns this run.
		if e.active[run.ID] != nil || e.cleaning[run.ID] {
			continue
		}
		prepared, runnable := e.prepareRunForDispatch(run)
		// Skip runs that remain waiting, sleeping in backoff, or failed lease recovery.
		if !runnable {
			continue
		}
		e.dispatchPreparedLocked(prepared)
	}
}

// dispatchPreparedLocked routes one ready run to either bounded cleanup or bounded pod execution.
func (e *Engine) dispatchPreparedLocked(run Run) {
	// Finished attempts reap their namespace and image without occupying an execution pod slot.
	if run.Status == "cleanup" {
		// Enforce the bounded background cleanup ceiling.
		if len(e.cleaning) < e.cleanupLimit() {
			e.startCleanupLocked(run)
		}
		return
	}
	// Keep running pod usage bounded independently of queue length and pending cleanups.
	if len(e.active) >= e.limit {
		return
	}
	ctx, cancel := context.WithCancel(e.ctx)
	e.active[run.ID] = cancel
	e.wg.Add(1)
	go e.work(ctx, run, cancel)
}

// startCleanupLocked launches one tracked background cleanup worker for run (caller holds e.mu).
func (e *Engine) startCleanupLocked(run Run) {
	e.cleaning[run.ID] = true
	e.wg.Add(1)
	go e.runCleanup(run)
}

// runCleanup reconciles transient run resources, releases its cleanup slot and wakes the scheduler.
func (e *Engine) runCleanup(run Run) {
	defer e.wg.Done()
	e.cleanup(run)
	e.mu.Lock()
	delete(e.cleaning, run.ID)
	e.mu.Unlock()
	e.notify()
}

// prepareRunForDispatch recovers stale leases, wakes ready waiting runs, and enforces backoff delays.
func (e *Engine) prepareRunForDispatch(run Run) (Run, bool) {
	var err error
	// An inactive running lease can remain after a failed durable terminal write.
	if run.Status == "running" {
		run, err = e.recoverRun(run)
		// A failed recovery write cannot grant a replacement execution lease.
		if err != nil {
			return run, false
		}
	}
	// Waiting runs stay idle with zero pod cost until their signal arrives or deadline passes.
	if run.Status == "waiting" && !e.wakeWaitingRun(&run) {
		return run, false
	}
	// Backoff releases the pod and worker slot while retaining a durable wake time.
	if run.ReadyAt > time.Now().UnixMilli() {
		return run, false
	}
	return run, true
}

// work owns one pod attempt, then releases its execution slot immediately into bounded cleanup.
func (e *Engine) work(ctx context.Context, run Run, cancel context.CancelFunc) {
	defer e.wg.Done()
	defer cancel()
	// Existing cleanup intent must finish before an attempt can be claimed.
	if run.Status == "queued" {
		e.execute(ctx, run.ID)
	}
	e.handoffToCleanup(run)
}

// handoffToCleanup frees the active execution slot and starts tracked resource reclamation.
func (e *Engine) handoffToCleanup(run Run) {
	e.mu.Lock()
	delete(e.active, run.ID)
	// Always attach cleanup immediately when capacity allows or shutdown is already in progress.
	if !e.cleaning[run.ID] && (len(e.cleaning) < e.cleanupLimit() || e.ctx.Err() != nil) {
		e.startCleanupLocked(run)
	}
	e.mu.Unlock()
	e.notify()
}

// execute persists the pod attempt before constructing its private transport.
func (e *Engine) execute(ctx context.Context, id string) {
	e.mu.Lock()
	run, err := e.Get(id)
	// Cancellation or another transition may have superseded the queued snapshot.
	if err != nil || run.Status != "queued" {
		e.mu.Unlock()
		return
	}
	run.Status, run.Code = "running", ""
	run.Attempt++
	err = e.commit(&run, nil, event("attempt-started", nil, nil))
	e.mu.Unlock()
	// No pod may run before its attempt identity is durable.
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(run.Request.Timeout)*time.Second)
	err = e.exchange(ctx, run)
	cancel()
	e.finishAttempt(run.ID, err)
}

// exchange drains the streaming transport and closes both directions on every failure path.
func (e *Engine) exchange(ctx context.Context, run Run) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	requests, workerOutput, err := os.Pipe()
	// OS pipes avoid exec's stdin-copy goroutine retaining an exited worker indefinitely.
	if err != nil {
		return err
	}
	defer requests.Close()
	defer workerOutput.Close()
	workerInput, replies, err := os.Pipe()
	// Close the first pair even when descriptor allocation for the second pair fails.
	if err != nil {
		return err
	}
	defer replies.Close()
	defer workerInput.Close()
	finished := make(chan error, 1)
	// Runtime transport owns the pod attachment, never an externally reachable worker API.
	go func() {
		err := e.executor.Execute(ctx, run, workerInput, workerOutput)
		workerInput.Close()
		workerOutput.Close()
		finished <- err
	}()
	// Cancellation must wake a protocol reader even when a worker never sends another frame.
	stop := context.AfterFunc(ctx, func() { requests.Close(); replies.Close() })
	defer stop()
	wire := workflowkit.NewWire(requests, replies)
	err = wire.Write(workflowkit.Reply{Action: "start", RunID: run.ID, Data: run.Request.Input})
	// Do not dispatch commands until the complete initial input has been delivered.
	if err == nil {
		err = e.commands(run, wire)
	}
	replies.Close()
	// A rejected protocol must terminate the worker instead of waiting for its full deadline.
	if err != nil {
		cancel()
	}
	return errors.Join(err, <-finished)
}

// finishAttempt preserves completed protocol outcomes and classifies lost responses conservatively.
func (e *Engine) finishAttempt(id string, executionError error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	run, err := e.Get(id)
	// A completion or cancellation already committed its cleanup intent.
	if err != nil || run.Status != "running" {
		return
	}
	outcome := "failed"
	code := "WORKFLOW_PROCESS_FAILED"
	// Shutdown recovery can continue only through the same checkpoint-safety rules as restart.
	if e.ctx.Err() != nil || executionError != nil {
		outcome, err = e.interruptedOutcome(run)
		code = "WORKFLOW_INTERRUPTED"
		outcome = e.recoveryBackoff(&run, outcome)
	}
	// An unexpected successful process exit still needs an explicit protocol completion.
	if executionError == nil {
		code = "WORKFLOW_INCOMPLETE"
	}
	// Unreadable activity state cannot authorize repeating effects.
	if err != nil {
		outcome = "blocked"
	}
	// Replay divergence cannot be repaired by repeating the same immutable program.
	if errors.Is(executionError, ErrConflict) {
		outcome, code = "blocked", "WORKFLOW_NONDETERMINISTIC"
	}
	// Exhausted history capacity needs operator attention rather than automatic replay.
	if errors.Is(executionError, ErrHistoryLimit) {
		outcome, code = "failed", "WORKFLOW_HISTORY_LIMIT"
	}
	run.Status, run.Outcome, run.Code = "cleanup", outcome, code
	_ = e.commit(&run, nil, event("attempt-interrupted", nil, nil))
}

// recoveryBackoff bounds repeated transport failures without penalizing controller shutdown.
func (e *Engine) recoveryBackoff(run *Run, outcome string) string {
	// Only an otherwise safe automatic retry consumes the transport failure budget.
	if e.ctx.Err() != nil || outcome != "queued" {
		return outcome
	}
	run.Recoveries++
	run.ReadyAt = time.Now().Add(time.Duration(run.Recoveries) * time.Second).UnixMilli()
	// A stable failure requires an explicit operator resume after three attempts.
	if run.Recoveries >= 3 {
		return "failed"
	}
	return outcome
}

// cleanup retains its durable retry intent until pods, scratch storage and transient images are gone.
func (e *Engine) cleanup(fallback Run) {
	id := fallback.ID
	e.mu.Lock()
	run, err := e.Get(id)
	e.mu.Unlock()
	// Even a database failure must not strand the already-owned pod and scratch resources.
	if err != nil {
		run = fallback
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	// Namespace deletion must be confirmed before scheduling any replacement.
	if err := e.executor.Cleanup(ctx, run); err != nil {
		e.deferCleanup(id)
		return
	}
	e.finalizeCleanedRun(id)
}

// finalizeCleanedRun commits the post-cleanup run status and notifies synchronous waiters or the scheduler.
func (e *Engine) finalizeCleanedRun(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	run, err := e.Get(id)
	// Re-read cancellation and other lifecycle changes after external cleanup.
	if err != nil {
		return
	}
	// Physical cleanup may complete before a previously failed terminal write can be repaired.
	if run.Status == "running" {
		run.Outcome, err = e.interruptedOutcome(run)
		// Preserve the running lease when its recovery safety cannot be established.
		if err != nil {
			return
		}
		run.Status = "cleanup"
	}
	// Only a durable cleanup outcome can become a terminal receipt.
	if run.Status != "cleanup" || !e.releaseTerminalArtifacts(run) {
		return
	}
	run.Status, run.Outcome = run.Outcome, ""
	restoreTimerWake(&run)
	_ = e.commit(&run, nil, event("resources-cleaned", nil, nil))
	// Wake any synchronous callers waiting for a terminal run outcome.
	if isTerminalStatus(run.Status) {
		e.notifyWaiters(run)
	}
	// Re-notify the scheduler immediately when a buffered signal already satisfies a waiting run.
	if run.Status == "queued" && run.ReadyAt == 0 {
		e.notify()
	}
}

// releaseTerminalArtifacts drops pinned executables once a run reaches a final non-resumable state.
func (e *Engine) releaseTerminalArtifacts(run Run) bool {
	// Keep pinned executables for resumable, failed, blocked, or waiting runs.
	if run.Outcome != "succeeded" && run.Outcome != "cancelled" {
		return true
	}
	return e.executor.Release(run) == nil
}

// restoreTimerWake re-arms ReadyAt after a sleeping workflow pod has been cleaned up.
func restoreTimerWake(run *Run) {
	// A sleeping timer preserves WakeAt as its next dispatch ReadyAt.
	if run.Status == "queued" && run.WakeAt > 0 {
		run.ReadyAt, run.WakeAt = run.WakeAt, 0
		return
	}
	// If a signal arrived while the waiting pod was cleaning up, queue immediately.
	if run.Status == "waiting" && run.WaitingSignal != "" && len(run.Signals[run.WaitingSignal]) > 0 {
		run.Status, run.WakeAt, run.ReadyAt = "queued", 0, 0
	}
}

// deferCleanup retains a visible failure and avoids tight cluster retries while resources are unavailable.
func (e *Engine) deferCleanup(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	run, err := e.Get(id)
	// Lifecycle changes committed during cleanup keep their own outcome.
	if err != nil || run.Status != "cleanup" {
		return
	}
	run.ReadyAt = time.Now().Add(5 * time.Second).UnixMilli()
	_ = e.commit(&run, nil, event("cleanup-pending", nil, nil))
}
