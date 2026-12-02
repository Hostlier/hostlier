package workflowrun

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"hostlier/pkg/workflowkit"
)

const maxBufferedSignals = 100

// signalWaitSpec captures the optional wait timeout sent by a worker's WaitForSignal call.
type signalWaitSpec struct {
	TimeoutMs int64 `json:"timeoutMs,omitempty"`
}

// signalWaitState persists the awaited signal name and optional wall-clock timeout deadline.
type signalWaitState struct {
	Signal   string `json:"signal"`
	Deadline int64  `json:"deadline,omitempty"`
}

// isTerminalStatus reports whether a workflow run will perform no further pod attempts without manual resume.
func isTerminalStatus(status string) bool {
	return status == "succeeded" || status == "failed" || status == "blocked" || status == "cancelled"
}

// Signal delivers an external JSON payload to a durable workflow run, waking it if it is waiting on that signal.
func (e *Engine) Signal(id, signalName string, payload json.RawMessage) (Run, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	// Validate signal name and JSON payload size before reading or mutating run state.
	if !idPattern.MatchString(signalName) || !validData(payload) {
		return Run{}, errors.New("signal requires a valid name and JSON payload smaller than 64 KiB")
	}
	run, err := e.Get(id)
	// Missing runs cannot accept external signals.
	if err != nil {
		return Run{}, err
	}
	// Only application workflows consume external signals.
	if run.ExecutionKind() != Application {
		return Run{}, errors.New("deployment workflows do not accept external signals")
	}
	// Terminal runs cannot be woken by external signals.
	if isTerminalStatus(run.Status) {
		return Run{}, errors.New("cannot signal a completed or cancelled workflow run")
	}
	// Bound total buffered signals to protect encrypted run state size.
	if countBufferedSignals(run.Signals) >= maxBufferedSignals {
		return Run{}, errors.New("workflow buffered signal limit reached")
	}
	// Initialize the per-signal buffer map on the first signal delivered to this run.
	if run.Signals == nil {
		run.Signals = map[string][]json.RawMessage{}
	}
	run.Signals[signalName] = append(run.Signals[signalName], payload)
	return e.commitSignalDelivery(&run, signalName, payload)
}

// commitSignalDelivery wakes a matching waiting run or buffers the signal for later consumption.
func (e *Engine) commitSignalDelivery(run *Run, signalName string, payload json.RawMessage) (Run, error) {
	kind := "signal-buffered"
	// Wake a waiting run immediately when the delivered signal matches its paused step.
	if run.Status == "waiting" && run.WaitingSignal == signalName {
		run.Status, run.WakeAt, run.ReadyAt = "queued", 0, 0
		kind = "signal-delivered"
	}
	data, _ := json.Marshal(struct {
		Signal  string          `json:"signal"`
		Payload json.RawMessage `json:"payload"`
	}{Signal: signalName, Payload: payload})
	// Persist the buffered signal or wake transition before notifying the scheduler.
	if err := e.commit(run, nil, event(kind, nil, data)); err != nil {
		return Run{}, err
	}
	// Prompt the scheduler when a waiting run became immediately runnable.
	if kind == "signal-delivered" {
		e.notify()
	}
	return *run, nil
}

// countBufferedSignals totals queued signals across all signal names on one run.
func countBufferedSignals(signals map[string][]json.RawMessage) int {
	total := 0
	// Sum lengths across every distinct signal name.
	for _, list := range signals {
		total += len(list)
	}
	return total
}

// popSignal dequeues the oldest buffered payload for signalName if one is available.
func popSignal(run *Run, signalName string) (json.RawMessage, bool) {
	queue := run.Signals[signalName]
	// Absence of queued payloads means the workflow must pause or time out.
	if len(queue) == 0 {
		return nil, false
	}
	payload := queue[0]
	// Drop the map key once its last buffered payload has been consumed.
	if len(queue) == 1 {
		delete(run.Signals, signalName)
	} else {
		run.Signals[signalName] = queue[1:]
	}
	return payload, true
}

// parseSignalWaitSpec validates step/signal identifiers and optional timeout bounds.
func parseSignalWaitSpec(message workflowkit.Message) (signalWaitSpec, error) {
	var spec signalWaitSpec
	// Reject invalid step IDs or signal names before parsing JSON.
	if !idPattern.MatchString(message.ID) || !idPattern.MatchString(message.Name) {
		return spec, ErrConflict
	}
	// Reject malformed or out-of-range signal timeouts.
	if err := json.Unmarshal(message.Data, &spec); err != nil || spec.TimeoutMs < 0 || spec.TimeoutMs > 365*24*3600*1000 {
		return spec, errors.New("invalid workflow signal timeout")
	}
	return spec, nil
}

// signalWait handles a durable WaitForSignal command, consuming buffered signals or releasing the pod.
func (e *Engine) signalWait(s *session, run *Run, message workflowkit.Message) (workflowkit.Reply, bool, error) {
	// Sequential execution prevents overlapping signals and activities.
	if s.step != nil || s.position >= 1000 {
		return workflowkit.Reply{}, false, ErrConflict
	}
	spec, err := parseSignalWaitSpec(message)
	// Reject invalid wait identifiers or timeouts before consulting persisted steps.
	if err != nil {
		return workflowkit.Reply{}, false, err
	}
	step, err := e.journal.WorkflowStep(run.ID, s.position)
	// A failed history read must never fabricate a fresh signal wait.
	if err != nil {
		return workflowkit.Reply{}, false, err
	}
	// Existing signal steps must replay deterministically.
	if step != nil {
		return e.existingSignalWait(s, run, step, message)
	}
	// A new step is allowed only at the end of recorded work.
	if s.position != run.Steps {
		return workflowkit.Reply{}, false, ErrConflict
	}
	return e.createSignalStep(s, run, message, spec.TimeoutMs)
}

// createSignalStep consumes a buffered signal immediately or pauses the run and releases its pod.
func (e *Engine) createSignalStep(s *session, run *Run, message workflowkit.Message, timeoutMs int64) (workflowkit.Reply, bool, error) {
	stepName := "$signal:" + message.Name
	// Consume a pre-delivered signal immediately without releasing the pod.
	if payload, ok := popSignal(run, message.Name); ok {
		step := &Step{Index: s.position, ID: message.ID, Name: stepName, Input: message.Data, ResumeSafe: true, Recovery: CheckpointRecovery, Status: "completed", Output: payload}
		run.Steps++
		run.WaitingSignal = ""
		err := e.commit(run, step, event("signal-received", step, payload))
		// Advance replay position only after the consumed signal is durably committed.
		if err == nil {
			s.position++
		}
		return workflowkit.Reply{Action: "replay", Data: payload}, false, err
	}
	var deadline int64
	// Compute a wall-clock timeout deadline only when a positive timeout was requested.
	if timeoutMs > 0 {
		deadline = time.Now().UnixMilli() + timeoutMs
	}
	out, _ := json.Marshal(signalWaitState{Signal: message.Name, Deadline: deadline})
	step := &Step{Index: s.position, ID: message.ID, Name: stepName, Input: message.Data, ResumeSafe: true, Recovery: CheckpointRecovery, Status: "waiting", Output: out}
	run.Steps++
	run.Status, run.Outcome, run.Code = "cleanup", "waiting", ""
	run.WaitingSignal, run.ReadyAt, run.WakeAt = message.Name, 0, deadline
	err := e.commit(run, step, event("signal-waiting", step, out))
	return workflowkit.Reply{Action: "wait", Data: out}, true, err
}

// existingSignalWait replays a completed/timed-out signal or resolves a waiting signal upon wake.
func (e *Engine) existingSignalWait(s *session, run *Run, step *Step, message workflowkit.Message) (workflowkit.Reply, bool, error) {
	stepName := "$signal:" + message.Name
	// Verify deterministic step identity, signal name, and timeout specification.
	if step.ID != message.ID || step.Name != stepName || !sameJSON(step.Input, message.Data) {
		return workflowkit.Reply{}, false, ErrConflict
	}
	// Completed signals replay their recorded JSON payload deterministically.
	if step.Status == "completed" {
		s.position++
		return workflowkit.Reply{Action: "replay", Data: step.Output}, false, nil
	}
	// Timed-out signals replay their deterministic timeout outcome.
	if step.Status == "timed_out" {
		s.position++
		return workflowkit.Reply{Action: "timeout"}, false, nil
	}
	return e.resolveWaitingSignal(s, run, step, message.Name)
}

// resolveWaitingSignal checks buffered delivery first, then deadline expiration, or yields again.
func (e *Engine) resolveWaitingSignal(s *session, run *Run, step *Step, signalName string) (workflowkit.Reply, bool, error) {
	// A delivered signal satisfies the wait even if the deadline was reached concurrently.
	if payload, ok := popSignal(run, signalName); ok {
		step.Status, step.Output = "completed", payload
		run.WaitingSignal, run.ReadyAt, run.WakeAt = "", 0, 0
		err := e.commit(run, step, event("signal-received", step, payload))
		// Advance replay position only after the received signal commits cleanly.
		if err == nil {
			s.position++
		}
		return workflowkit.Reply{Action: "replay", Data: payload}, false, err
	}
	var state signalWaitState
	// Corrupt waiting state cannot be resolved safely.
	if err := json.Unmarshal(step.Output, &state); err != nil {
		return workflowkit.Reply{}, false, ErrConflict
	}
	// Fire a durable timeout once the wall-clock deadline has elapsed.
	if state.Deadline > 0 && time.Now().UnixMilli() >= state.Deadline {
		step.Status = "timed_out"
		run.WaitingSignal, run.ReadyAt, run.WakeAt = "", 0, 0
		err := e.commit(run, step, event("signal-timed-out", step, step.Output))
		// Advance replay position only after the timeout outcome commits cleanly.
		if err == nil {
			s.position++
		}
		return workflowkit.Reply{Action: "timeout"}, false, err
	}
	run.Status, run.Outcome, run.Code = "cleanup", "waiting", ""
	run.WaitingSignal, run.ReadyAt, run.WakeAt = signalName, 0, state.Deadline
	err := e.commit(run, step, event("signal-waiting", step, step.Output))
	return workflowkit.Reply{Action: "wait", Data: step.Output}, true, err
}

// wakeWaitingRun promotes a paused waiting run back to queued once a signal or deadline triggers.
func (e *Engine) wakeWaitingRun(run *Run) bool {
	hasSignal := run.WaitingSignal != "" && len(run.Signals[run.WaitingSignal]) > 0
	timedOut := run.WakeAt > 0 && time.Now().UnixMilli() >= run.WakeAt
	// Leave waiting runs untouched while neither signal nor deadline has fired.
	if !hasSignal && !timedOut {
		return false
	}
	run.Status, run.WakeAt, run.ReadyAt = "queued", 0, 0
	return e.commit(run, nil, event("signal-wake", nil, nil)) == nil
}

// WaitForCompletion blocks until run id reaches a terminal status or ctx is cancelled.
func (e *Engine) WaitForCompletion(ctx context.Context, id string) (Run, error) {
	e.mu.Lock()
	run, err := e.Get(id)
	// Return immediately if the run is missing or already finished.
	if err != nil || isTerminalStatus(run.Status) {
		e.mu.Unlock()
		return run, err
	}
	ch := make(chan Run, 1)
	e.waiters[id] = append(e.waiters[id], ch)
	e.mu.Unlock()

	// Wait for terminal completion, caller cancellation, or engine shutdown.
	select {
	// Return the terminal run snapshot delivered by notifyWaiters.
	case finished := <-ch:
		return finished, nil
	// Unregister the waiter when the HTTP or caller context expires.
	case <-ctx.Done():
		e.removeWaiter(id, ch)
		return Run{}, ctx.Err()
	// Unregister the waiter when the workflow engine is shutting down.
	case <-e.ctx.Done():
		e.removeWaiter(id, ch)
		return Run{}, e.ctx.Err()
	}
}

// notifyWaiters wakes all synchronous waiters registered for a terminal run (caller holds e.mu).
func (e *Engine) notifyWaiters(run Run) {
	list := e.waiters[run.ID]
	// Fast path when no synchronous caller is waiting on this run.
	if len(list) == 0 {
		return
	}
	delete(e.waiters, run.ID)
	// Deliver the terminal snapshot without blocking under the mutex.
	for _, ch := range list {
		// Non-blocking send protects the scheduler mutex if a waiter already exited.
		select {
		// Deliver the terminal snapshot to an active buffered waiter.
		case ch <- run:
		// Skip channels whose buffer is already full.
		default:
		}
	}
}

// removeWaiter unregisters a timed-out or cancelled WaitForCompletion channel.
func (e *Engine) removeWaiter(id string, target chan Run) {
	e.mu.Lock()
	defer e.mu.Unlock()
	list := e.waiters[id]
	// Remove the matching channel while preserving remaining waiters.
	for i, ch := range list {
		// Splice out the exact channel registered by this timed-out caller.
		if ch == target {
			list = append(list[:i], list[i+1:]...)
			break
		}
	}
	// Delete the map entry once the last waiter for this run has been removed.
	if len(list) == 0 {
		delete(e.waiters, id)
	} else {
		e.waiters[id] = list
	}
}
