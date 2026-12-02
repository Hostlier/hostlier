package workflowrun

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"time"

	"hostlier/pkg/workflowkit"
)

// session tracks replay position for exactly one controller-owned pod attachment.
type session struct {
	runID    string
	attempt  int
	position int
	hello    bool
	step     *Step
}

// commands interprets sequential worker requests; the database remains authoritative.
func (e *Engine) commands(run Run, wire *workflowkit.Wire) error {
	s := &session{runID: run.ID, attempt: run.Attempt}
	// A completed workflow closes the stream after its final durable acknowledgement.
	for {
		var command workflowkit.Message
		// EOF without explicit completion is classified by finishAttempt.
		if err := wire.Read(&command); err != nil {
			return err
		}
		reply, done, err := e.command(s, command)
		// Errors are bounded public codes, never author diagnostics or checkpoint values.
		if err != nil {
			reply = workflowkit.Reply{Error: "Workflow command rejected; inspect retained history"}
		}
		// Skip writing a second ready reply when absorbing a duplicate pre-activity hello retry.
		if err == nil && reply.Action == "" {
			continue
		}
		writeErr := wire.Write(reply)
		// A missing acknowledgement cannot authorize another activity in this process.
		if err != nil || writeErr != nil {
			return errors.Join(err, writeErr)
		}
		// End the attachment only after its terminal reply was sent.
		if done {
			return nil
		}
	}
}

// command fences old pods against cancellation and changed attempts before any durable write.
func (e *Engine) command(s *session, message workflowkit.Message) (workflowkit.Reply, bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	run, err := e.Get(s.runID)
	// No old worker may publish a checkpoint after revocation or recovery.
	if err != nil || run.Status != "running" || run.Attempt != s.attempt {
		return workflowkit.Reply{}, false, ErrConflict
	}
	// Every worker must bind its authored identity before executing any orchestration.
	if message.Kind == "hello" {
		return e.hello(s, &run, message)
	}
	// Activity admission requires the workflow identity handshake first.
	if !s.hello {
		return workflowkit.Reply{}, false, errors.New("missing workflow hello")
	}
	return e.dispatchCommand(s, &run, message)
}

// sameWorkflowIdentity reports whether a hello frame matches the run's recorded authored identity.
func sameWorkflowIdentity(run *Run, message workflowkit.Message) bool {
	return run.Name == message.Name && run.Version == message.Version
}

// hello detects accidental or incompatible binaries before activity admission.
func (e *Engine) hello(s *session, run *Run, message workflowkit.Message) (workflowkit.Reply, bool, error) {
	// Reject invalid authored identity before inspecting or mutating session state.
	if !idPattern.MatchString(message.Name) || !idPattern.MatchString(message.Version) {
		return workflowkit.Reply{}, false, ErrConflict
	}
	// Absorb duplicate pre-activity hello frames from worker handshake retries without emitting a second ready reply.
	if s.hello {
		// Reject mismatched identities or hello frames emitted after workflow activity began.
		if s.position != 0 || s.step != nil || !sameWorkflowIdentity(run, message) {
			return workflowkit.Reply{}, false, ErrConflict
		}
		return workflowkit.Reply{}, false, nil
	}
	// An existing history cannot adopt another authored workflow identity.
	if run.Name != "" && !sameWorkflowIdentity(run, message) {
		return workflowkit.Reply{}, false, ErrConflict
	}
	run.Name, run.Version = message.Name, message.Version
	s.hello = true
	err := e.commit(run, nil, event("worker-ready", nil, nil))
	return workflowkit.Reply{Action: "ready"}, false, err
}

// dispatchCommand confines the protocol to recorded activities, checkpoints and terminal results.
func (e *Engine) dispatchCommand(s *session, run *Run, message workflowkit.Message) (workflowkit.Reply, bool, error) {
	// Every author-controlled value is bounded before journal serialization.
	if !validData(message.Data) {
		return workflowkit.Reply{}, false, errors.New("invalid workflow data")
	}
	// Preserve room for terminal metadata and cleanup after a noisy activity exhausts its history budget.
	if run.HistoryBytes+int64(len(message.Data)) > 64<<20 || run.Revision >= 10000 {
		return workflowkit.Reply{}, false, ErrHistoryLimit
	}
	// No arbitrary host command or filesystem path exists in this protocol.
	switch message.Kind {
	case "activity": // Reserve or replay one deterministic activity position.
		return e.activity(s, run, message)
	case "timer": // Schedule or replay one deterministic durable sleep timer.
		return e.timer(s, run, message)
	case "signal": // Wait for or replay one deterministic durable external signal.
		return e.signalWait(s, run, message)
	case "infra-op": // Execute or replay one controller-owned reusable infrastructure operation.
		return e.infraOp(s, run, message)
	case "checkpoint", "activity-completed", "activity-failed": // Mutate only the current reserved activity.
		return e.activityResult(s, run, message)
	case "finished", "failed": // Publish a terminal orchestration result.
		return e.completed(s, run, message)
	default: // Unknown extensions cannot silently change execution semantics.
		return workflowkit.Reply{}, false, errors.New("unsupported workflow command")
	}
}

// activity checks history order and inputs before granting permission to execute code.
func (e *Engine) activity(s *session, run *Run, message workflowkit.Message) (workflowkit.Reply, bool, error) {
	// Sequential execution prevents overlapping checkpoints or ambiguous step identities.
	if s.step != nil || !idPattern.MatchString(message.ID) || !idPattern.MatchString(message.Name) || s.position >= 1000 {
		return workflowkit.Reply{}, false, ErrConflict
	}
	step, err := e.journal.WorkflowStep(run.ID, s.position)
	// A failed history read must never rerun an existing effect.
	if err != nil {
		return workflowkit.Reply{}, false, err
	}
	// An existing position must be reconciled against its original receipt.
	if step != nil {
		return e.existingActivity(s, run, step, message)
	}
	// A new position is allowed only after replay reaches the end of recorded work.
	if s.position != run.Steps {
		return workflowkit.Reply{}, false, ErrConflict
	}
	step = &Step{Index: s.position, ID: message.ID, Name: message.Name, Input: message.Data, ResumeSafe: message.ResumeSafe}
	run.Steps++
	return e.beginActivity(s, run, step)
}

// existingActivity rejects nondeterministic changes and reuses completed results without side effects.
func (e *Engine) existingActivity(s *session, run *Run, step *Step, message workflowkit.Message) (workflowkit.Reply, bool, error) {
	// Sequence, logical identity, input and retry contract are all part of deterministic history.
	if step.ID != message.ID || step.Name != message.Name || step.ResumeSafe != message.ResumeSafe || !sameJSON(step.Input, message.Data) {
		return workflowkit.Reply{}, false, ErrConflict
	}
	// Recorded results are replayed even if the external world has since changed.
	if step.Status == "completed" {
		s.position++
		return workflowkit.Reply{Action: "replay", Data: step.Output}, false, nil
	}
	// Retrying an uncheckpointed non-idempotent activity is never implied by replay.
	if !step.ResumeSafe {
		return workflowkit.Reply{}, false, errors.New("activity cannot safely resume")
	}
	return e.beginActivity(s, run, step)
}

// beginActivity commits a started receipt before returning an execution capability.
func (e *Engine) beginActivity(s *session, run *Run, step *Step) (workflowkit.Reply, bool, error) {
	step.Recovery = ManualRecovery
	// Explicit safe resumption never grants infrastructure inspection authority.
	if step.ResumeSafe {
		step.Recovery = CheckpointRecovery
	}
	item := BeginActivity(run, step)
	// A lost start acknowledgement remains recoverable under the activity's explicit safety contract.
	if err := e.commit(run, step, item); err != nil {
		return workflowkit.Reply{}, false, err
	}
	s.step = step
	return workflowkit.Reply{Action: "execute", Execution: run.ID + "/" + step.ID, Attempt: step.Attempt, Checkpoint: step.Checkpoint}, false, nil
}

// parseTimerWake resolves either a relative durationMs or an absolute wakeAt timestamp.
func parseTimerWake(data json.RawMessage, now int64) (int64, error) {
	var spec struct {
		DurationMs int64 `json:"durationMs"`
		WakeAt     int64 `json:"wakeAt"`
	}
	// Reject malformed timer payloads before persisting timer state.
	if err := json.Unmarshal(data, &spec); err != nil {
		return 0, errors.New("invalid workflow timer duration")
	}
	// Absolute wall-clock timers accept any positive Unix millisecond timestamp.
	if spec.WakeAt > 0 && spec.DurationMs == 0 {
		return spec.WakeAt, nil
	}
	// Relative timers require a positive duration up to 365 days.
	if spec.DurationMs <= 0 || spec.DurationMs > 365*24*3600*1000 || spec.WakeAt != 0 {
		return 0, errors.New("invalid workflow timer duration")
	}
	return now + spec.DurationMs, nil
}

// timer durably schedules a sleep step or replays a fired timer without holding a worker pod.
func (e *Engine) timer(s *session, run *Run, message workflowkit.Message) (workflowkit.Reply, bool, error) {
	// Sequential execution prevents overlapping timers and activities.
	if s.step != nil || !idPattern.MatchString(message.ID) || s.position >= 1000 {
		return workflowkit.Reply{}, false, ErrConflict
	}
	now := time.Now().UnixMilli()
	wakeAt, err := parseTimerWake(message.Data, now)
	// Reject invalid timer durations or timestamps before reading history.
	if err != nil {
		return workflowkit.Reply{}, false, err
	}
	step, err := e.journal.WorkflowStep(run.ID, s.position)
	// A failed history read must never fabricate a fresh timer.
	if err != nil {
		return workflowkit.Reply{}, false, err
	}
	// Existing timer steps must replay deterministically.
	if step != nil {
		return e.existingTimer(s, run, step, message)
	}
	// A new step is allowed only at the end of recorded work.
	if s.position != run.Steps {
		return workflowkit.Reply{}, false, ErrConflict
	}
	out, _ := json.Marshal(struct {
		WakeAt int64 `json:"wakeAt"`
	}{WakeAt: wakeAt})
	// An already-elapsed wall-clock timer completes immediately without releasing the pod.
	if now >= wakeAt {
		step = &Step{Index: s.position, ID: message.ID, Name: "$timer", Input: message.Data, ResumeSafe: true, Recovery: CheckpointRecovery, Status: "completed", Output: out}
		run.Steps++
		err = e.commit(run, step, event("timer-fired", step, out))
		// Advance replay position only after the immediate timer completion commits.
		if err == nil {
			s.position++
		}
		return workflowkit.Reply{Action: "replay", Data: out}, false, err
	}
	step = &Step{Index: s.position, ID: message.ID, Name: "$timer", Input: message.Data, ResumeSafe: true, Recovery: CheckpointRecovery, Status: "sleeping", Output: out}
	run.Steps++
	run.Status, run.Outcome, run.Code = "cleanup", "queued", ""
	run.ReadyAt, run.WakeAt = 0, wakeAt
	err = e.commit(run, step, event("timer-scheduled", step, out))
	return workflowkit.Reply{Action: "sleep", Data: out}, true, err
}

// existingTimer checks determinism and fires or continues sleeping according to persisted wakeAt.
func (e *Engine) existingTimer(s *session, run *Run, step *Step, message workflowkit.Message) (workflowkit.Reply, bool, error) {
	// Verify deterministic step identity, kind, and timer parameters before replaying.
	if step.ID != message.ID || step.Name != "$timer" || !sameJSON(step.Input, message.Data) {
		return workflowkit.Reply{}, false, ErrConflict
	}
	// Completed timers replay immediately without sleeping again.
	if step.Status == "completed" {
		s.position++
		return workflowkit.Reply{Action: "replay", Data: step.Output}, false, nil
	}
	var state struct {
		WakeAt int64 `json:"wakeAt"`
	}
	// Corrupt sleeping timer state cannot be replayed safely.
	if err := json.Unmarshal(step.Output, &state); err != nil || state.WakeAt <= 0 {
		return workflowkit.Reply{}, false, ErrConflict
	}
	// Mark the timer completed once the persisted wakeAt timestamp has been reached.
	if time.Now().UnixMilli() >= state.WakeAt {
		step.Status = "completed"
		run.ReadyAt, run.WakeAt = 0, 0
		err := e.commit(run, step, event("timer-fired", step, step.Output))
		// Advance replay position only after the fired timer commits durably.
		if err == nil {
			s.position++
		}
		return workflowkit.Reply{Action: "replay", Data: step.Output}, false, err
	}
	run.Status, run.Outcome, run.Code = "cleanup", "queued", ""
	run.ReadyAt, run.WakeAt = 0, state.WakeAt
	err := e.commit(run, step, event("timer-sleeping", step, step.Output))
	return workflowkit.Reply{Action: "sleep", Data: step.Output}, true, err
}

// activityResult acknowledges checkpoints and completion only after the matching journal commit.
func (e *Engine) activityResult(s *session, run *Run, message workflowkit.Message) (workflowkit.Reply, bool, error) {
	step := s.step
	// Only the currently executing activity can change its checkpoint or terminal receipt.
	if step == nil || step.ID != message.ID {
		return workflowkit.Reply{}, false, ErrConflict
	}
	item := event(message.Kind, step, message.Data)
	// Checkpoint and success are intentionally separate transitions.
	switch message.Kind {
	case "checkpoint": // The checkpoint supersedes only this activity's previous checkpoint.
		item = SaveCheckpoint(step, message.Data)
	case "activity-completed": // Output is durable before workflow code can observe success.
		item = CompleteActivity(step, message.Data)
	case "activity-failed": // Preserve checkpoint and require an explicit later resume.
		step.Status = "failed"
		run.Status, run.Outcome, run.Code = "cleanup", "failed", "ACTIVITY_FAILED"
	}
	err := e.commit(run, step, item)
	// Advance the replay cursor only after successful completion was committed.
	if err == nil && message.Kind == "activity-completed" {
		s.position++
		s.step = nil
	}
	return workflowkit.Reply{Action: "saved"}, message.Kind == "activity-failed", err
}

// completed rejects early returns that skip historical activities or leave effects unresolved.
func (e *Engine) completed(s *session, run *Run, message workflowkit.Message) (workflowkit.Reply, bool, error) {
	// A different control-flow path cannot silently abandon recorded work.
	if s.step != nil || s.position != run.Steps {
		return workflowkit.Reply{}, false, ErrConflict
	}
	run.Status, run.Outcome = "cleanup", "succeeded"
	run.Result = message.Data
	// Failed workflow code retains its exact diagnostic in protected history.
	if message.Kind == "failed" {
		run.Outcome, run.Code, run.Result = "failed", "WORKFLOW_FAILED", nil
	}
	err := e.commit(run, nil, event(message.Kind, nil, message.Data))
	return workflowkit.Reply{Action: "saved"}, true, err
}

// sameJSON ignores object key ordering while preserving exact JSON value semantics.
func sameJSON(left, right json.RawMessage) bool {
	var a, b any
	first := json.NewDecoder(bytes.NewReader(left))
	first.UseNumber()
	second := json.NewDecoder(bytes.NewReader(right))
	second.UseNumber()
	// Invalid persisted inputs cannot match a fresh request.
	if first.Decode(&a) != nil || second.Decode(&b) != nil {
		return false
	}
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

// Playback verifies a portable history stream and calls the observer without executing user code.
func Playback(input io.Reader, observe func(Event) error) error {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 4096), 8<<20)
	var id string
	var sequence int64
	// JSONL playback is streaming and bounded even for long histories.
	for {
		var item Event
		err := readHistoryEvent(scanner, &item)
		// Only a nonempty, contiguous history has a valid end marker.
		if errors.Is(err, io.EOF) && sequence > 0 {
			return nil
		}
		// Malformed or oversized frames invalidate the exported history.
		if err != nil {
			return err
		}
		// A gap or unsupported format cannot be presented as valid replay.
		if !validHistoryPosition(item, sequence) {
			return errors.New("invalid workflow history sequence")
		}
		// A single export must never combine different executions.
		if id != "" && id != item.RunID {
			return errors.New("mixed workflow histories")
		}
		id, sequence = item.RunID, item.Sequence
		// Stop streaming when the observer cannot consume another event.
		if err := observe(item); err != nil {
			return err
		}
	}
}

// validHistoryPosition rejects unknown formats and gaps before displaying private history.
func validHistoryPosition(item Event, sequence int64) bool {
	return item.Version == 1 && item.Sequence == sequence+1 && digestPattern.MatchString(item.RunID)
}

// readHistoryEvent preserves strict JSONL validation with room for existing deployment receipts.
func readHistoryEvent(scanner *bufio.Scanner, item *Event) error {
	// EOF remains distinct from malformed or oversized history data.
	if !scanner.Scan() {
		// A size failure cannot look like a complete export.
		if err := scanner.Err(); err != nil {
			return err
		} // A size failure cannot look like a complete export.
		return io.EOF
	}
	decoder := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
	decoder.DisallowUnknownFields()
	// Exactly one event may occupy each history line.
	if err := decoder.Decode(item); err != nil {
		return err
	}
	// Concatenated objects must not hide events from sequence validation.
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("invalid workflow history frame")
	}
	return nil
}
