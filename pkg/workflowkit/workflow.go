package workflowkit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"time"
)

var portableName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]{0,99}$`)
var errWorkflowYielded = errors.New("workflow yielded for durable timer")
var helloRetryInterval = 250 * time.Millisecond

// ErrSignalTimeout reports that a durable WaitForSignal step reached its deadline without a signal.
var ErrSignalTimeout = errors.New("workflow signal timed out")

// Activity is an authored unit of work. ResumeSafe explicitly permits retry from its checkpoint.
// It promises that effects after the last acknowledged checkpoint can safely repeat.
type Activity struct {
	Deployment *DeploymentActivity
	ResumeSafe bool
	Run        func(*ActivityContext, json.RawMessage) (any, error)
}

// Definition separates deterministic orchestration from activity effects.
type Definition struct {
	Deployment    *Deployment
	Name, Version string
	Activities    map[string]Activity
	Run           func(*Context, json.RawMessage) (any, error)
}

// Program is a validated workflow executable, not an HTTP service.
type Program struct{ definition Definition }

// BuildWorkflow validates the complete executable contract without running user code.
func BuildWorkflow(definition Definition) (*Program, error) {
	// Deployment graphs use the same builder while preserving explicit controller planning.
	if definition.Deployment != nil {
		return buildDeployment(definition)
	}
	// Names and versions remain stable across replay of one executable digest.
	if !portableName.MatchString(definition.Name) || !portableName.MatchString(definition.Version) || definition.Run == nil {
		return nil, errors.New("workflow requires a portable name, version and Run function")
	}
	// Keep declaration and replay state bounded.
	if len(definition.Activities) > 256 {
		return nil, errors.New("too many workflow activities")
	}
	activities := make(map[string]Activity, len(definition.Activities))
	// Copy the registry so later caller changes cannot alter an execution's dispatch.
	for name, activity := range definition.Activities {
		// Every registered activity has one named implementation.
		if !portableName.MatchString(name) || activity.Run == nil || activity.Deployment != nil {
			return nil, errors.New("invalid workflow activity")
		}
		activities[name] = activity
	}
	definition.Activities = activities
	return &Program{definition: definition}, nil
}

// Serve executes one workflow attempt over private controller-owned pipes.
// Call it from main using os.Stdin/os.Stdout; stdout is reserved for this protocol.
func (p *Program) Serve(ctx context.Context, input io.Reader, output io.Writer) error {
	// Deployment graphs execute only after the controller has reviewed and approved a plan.
	if p.definition.Deployment != nil {
		return errors.New("submit DeploymentSpec through the controller deployment plan API")
	}
	wire := NewWire(input, output)
	var start Reply
	// An executable does nothing until the controller supplies a run identity.
	if err := wire.Read(&start); err != nil {
		return err
	}
	// Reject accidental standalone execution or a mismatched controller protocol.
	if start.Action != "start" || start.RunID == "" || !json.Valid(start.Data) {
		return errors.New("invalid workflow start")
	}
	w := &Context{Context: ctx, RunID: start.RunID, wire: wire, activities: p.definition.Activities}
	// Bind the recorded history to the executable's authored identity before user work.
	if err := p.handshake(w); err != nil {
		return err
	}
	result, err := p.definition.Run(w, start.Data)
	return p.finishServe(w, result, err)
}

// handshakeReply carries the single ready acknowledgement read during startup.
type handshakeReply struct {
	reply Reply
	err   error
}

// handshake binds authored workflow identity and retries hello if CRI attach dropped the initial stdout frame.
func (p *Program) handshake(w *Context) error {
	hello := Message{Kind: "hello", Name: p.definition.Name, Version: p.definition.Version}
	// Send the initial hello immediately so healthy attaches complete without waiting for a retry tick.
	if err := w.wire.Write(hello); err != nil {
		w.failure = err
		return err
	}
	replies := make(chan handshakeReply, 1)
	// Read the controller's ready reply concurrently so hello can be re-emitted if stdout attach raced stdin.
	go func() {
		var reply Reply
		err := w.wire.Read(&reply)
		replies <- handshakeReply{reply: reply, err: err}
	}()
	ticker := time.NewTicker(helloRetryInterval)
	defer ticker.Stop()
	// Re-emit hello on a short interval until the controller acknowledges ready or the transport closes.
	for {
		// Wait for controller readiness, caller cancellation, or the next handshake retry tick.
		select {
		case result := <-replies: // Process the controller's handshake response or EOF.
			return validateHandshakeReply(w, result.reply, result.err)
		case <-w.Done(): // Stop retrying immediately when the workflow context is cancelled.
			w.failure = w.Err()
			return w.failure
		case <-ticker.C: // Re-emit hello in case the container runtime dropped an early stdout frame.
			// Stop immediately if the stdout protocol stream is no longer writable.
			if err := w.wire.Write(hello); err != nil {
				w.failure = err
				return err
			}
		}
	}
}

// validateHandshakeReply verifies the controller's ready acknowledgement and records any fatal handshake error.
func validateHandshakeReply(w *Context, reply Reply, err error) error {
	// Reject controller protocol errors even when the underlying pipe read succeeded.
	if err == nil && reply.Error != "" {
		err = errors.New(reply.Error)
	}
	// Require an explicit ready action before entering deterministic workflow orchestration.
	if err == nil && reply.Action != "ready" {
		err = errors.New("unexpected workflow handshake reply")
	}
	w.failure = err
	return err
}

// finishServe publishes the workflow's terminal result or exits cleanly after a durable sleep yield.
func (p *Program) finishServe(w *Context, result any, err error) error {
	// An activity failure cannot be swallowed to publish a successful workflow.
	if w.failure != nil {
		return w.failure
	}
	// A durable sleep intentionally ends this pod attempt until the controller wakes it.
	if w.yielded || errors.Is(err, errWorkflowYielded) {
		return nil
	}
	// User diagnostics stay in protected history rather than API error envelopes.
	if err != nil {
		_, saveErr := w.exchange(Message{Kind: "failed", Data: diagnostic(err)})
		return errors.Join(err, saveErr)
	}
	data, err := json.Marshal(result)
	// Nonserializable outputs cannot become durable success.
	if err != nil {
		return err
	}
	_, err = w.exchange(Message{Kind: "finished", Data: data})
	return err
}

// Context exposes only recorded activity calls to deterministic workflow code.
// Use it sequentially: concurrency, I/O, clocks and randomness belong inside activities.
type Context struct {
	context.Context
	RunID      string
	wire       *Wire
	activities map[string]Activity
	failure    error
	yielded    bool
}

// Sleep durably suspends workflow execution for d, releasing the worker pod until wake time.
func Sleep(ctx *Context, id string, d time.Duration) error {
	// Reject non-positive or unbounded sleep durations before contacting the controller.
	if !portableName.MatchString(id) || d <= 0 || d > 365*24*time.Hour {
		return errors.New("sleep requires a portable step ID and positive duration up to 365 days")
	}
	data, err := json.Marshal(struct {
		DurationMs int64 `json:"durationMs"`
	}{DurationMs: d.Milliseconds()})
	// Reject sub-millisecond durations that round to zero milliseconds.
	if err != nil || d.Milliseconds() <= 0 {
		return errors.New("sleep duration must be at least 1ms")
	}
	reply, err := ctx.exchange(Message{Kind: "timer", ID: id, Data: data})
	// Propagate controller protocol or transport errors immediately.
	if err != nil {
		return err
	}
	// A completed timer replays immediately without releasing the worker pod.
	if reply.Action == "replay" {
		return nil
	}
	// Pending timers end this attempt cleanly so the controller can wake the workflow on schedule.
	if reply.Action == "sleep" {
		ctx.yielded = true
		return errWorkflowYielded
	}
	return errors.New("unexpected workflow timer reply")
}

// SleepUntil durably suspends workflow execution until the wall-clock instant at, releasing the worker pod.
func SleepUntil(ctx *Context, id string, at time.Time) error {
	// Reject invalid IDs or zero timestamps before contacting the controller.
	if !portableName.MatchString(id) || at.IsZero() {
		return errors.New("sleepUntil requires a portable step ID and non-zero timestamp")
	}
	data, err := json.Marshal(struct {
		WakeAt int64 `json:"wakeAt"`
	}{WakeAt: at.UnixMilli()})
	// Reject unserializable or non-positive timestamps.
	if err != nil || at.UnixMilli() <= 0 {
		return errors.New("sleepUntil requires a positive Unix timestamp")
	}
	reply, err := ctx.exchange(Message{Kind: "timer", ID: id, Data: data})
	// Propagate transport or protocol rejection immediately.
	if err != nil {
		return err
	}
	// A completed or already-elapsed timer replays immediately.
	if reply.Action == "replay" {
		return nil
	}
	// Pending timers end this attempt cleanly until the controller wakes it at wakeAt.
	if reply.Action == "sleep" {
		ctx.yielded = true
		return errWorkflowYielded
	}
	return errors.New("unexpected workflow timer reply")
}

// WaitForSignal durably suspends workflow execution until an external signal arrives or timeout elapses.
// A zero timeout waits indefinitely until a signal arrives or the run is cancelled.
func WaitForSignal[T any](ctx *Context, id, signalName string, timeout time.Duration) (T, error) {
	var result T
	// Bound step identity, signal name, and optional timeout before contacting the controller.
	if !portableName.MatchString(id) || !portableName.MatchString(signalName) || timeout < 0 || timeout > 365*24*time.Hour {
		return result, errors.New("waitForSignal requires portable step and signal IDs and a timeout up to 365 days")
	}
	data, err := json.Marshal(struct {
		TimeoutMs int64 `json:"timeoutMs,omitempty"`
	}{TimeoutMs: timeout.Milliseconds()})
	// Encoding failures must never emit malformed protocol frames.
	if err != nil {
		return result, err
	}
	reply, err := ctx.exchange(Message{Kind: "signal", ID: id, Name: signalName, Data: data})
	// Stop immediately on protocol or transport failure.
	if err != nil {
		return result, err
	}
	return decodeSignalReply[T](ctx, reply)
}

// decodeSignalReply turns a controller signal response into a typed payload, timeout, or pod yield.
func decodeSignalReply[T any](ctx *Context, reply Reply) (T, error) {
	var result T
	// A delivered signal replays its persisted JSON payload deterministically.
	if reply.Action == "replay" {
		err := json.Unmarshal(reply.Data, &result)
		return result, err
	}
	// A timed-out signal returns ErrSignalTimeout so workflow code can branch durably.
	if reply.Action == "timeout" {
		return result, ErrSignalTimeout
	}
	// A pending signal releases the worker pod until delivery or deadline.
	if reply.Action == "wait" {
		ctx.yielded = true
		return result, errWorkflowYielded
	}
	return result, errors.New("unexpected workflow signal reply")
}

// exchange stops further work after any ambiguous or rejected controller response.
func (c *Context) exchange(message Message) (Reply, error) {
	var reply Reply
	// Prevent fallback or deferred activities from writing onto a yielded workflow pipe.
	if c.yielded {
		return reply, errWorkflowYielded
	}
	// A previous failed acknowledgement invalidates this process's authority.
	if c.failure != nil {
		return reply, c.failure
	}
	err := c.wire.Write(message)
	// Read only after the complete request was delivered.
	if err == nil {
		err = c.wire.Read(&reply)
	}
	// A rejection is a protocol error even when the transport is healthy.
	if err == nil && reply.Error != "" {
		err = errors.New(reply.Error)
	}
	c.failure = err
	return reply, err
}

// Execute returns a completed activity's recorded result or executes it once under controller authority.
func Execute[I, O any](ctx *Context, id, name string, input I) (O, error) {
	var result O
	data, err := json.Marshal(input)
	// Validate before asking the controller to reserve an effect.
	if err != nil {
		return result, err
	}
	output, err := ctx.execute(id, name, data)
	// Decode only a durably acknowledged output.
	if err == nil {
		err = json.Unmarshal(output, &result)
	}
	return result, err
}

// execute resolves replay before creating any activity working directory.
func (c *Context) execute(id, name string, input json.RawMessage) (json.RawMessage, error) {
	activity, exists := c.activities[name]
	// Activity identity is explicit, including distinct IDs for iterations of a loop.
	if !exists || !portableName.MatchString(id) {
		return nil, errors.New("unknown activity or invalid activity ID")
	}
	reply, err := c.exchange(Message{Kind: "activity", ID: id, Name: name, Data: input, ResumeSafe: activity.ResumeSafe})
	// Completed work returns before invoking user code or allocating temporary resources.
	if err != nil || reply.Action == "replay" {
		return reply.Data, err
	}
	// Only the explicit execute response grants permission to call an activity.
	if reply.Action != "execute" {
		return nil, errors.New("invalid activity response")
	}
	return c.runActivity(id, activity, input, reply)
}

// runActivity confines scratch files to one attempt; persisted checkpoints survive its deletion.
func (c *Context) runActivity(id string, activity Activity, input json.RawMessage, reply Reply) (json.RawMessage, error) {
	directory, err := os.MkdirTemp("", "activity-")
	// Failure to allocate scratch space must never invoke user code.
	if err != nil {
		return nil, err
	}
	a := &ActivityContext{Context: c.Context, RunID: c.RunID, ExecutionID: reply.Execution, Attempt: reply.Attempt, WorkDir: directory, checkpoint: reply.Checkpoint, workflow: c, id: id}
	result, runErr := activity.Run(a, input)
	cleanupErr := os.RemoveAll(directory)
	runErr = errors.Join(runErr, cleanupErr)
	// A failed checkpoint acknowledgement prevents publishing success or continuing.
	if c.failure != nil {
		return nil, c.failure
	}
	// Activity failure remains observable even when the workflow catches its returned error.
	if runErr != nil {
		_, err := c.exchange(Message{Kind: "activity-failed", ID: id, Data: diagnostic(runErr)})
		c.failure = errors.Join(runErr, err)
		return nil, c.failure
	}
	data, err := json.Marshal(result)
	// Output encoding is part of successful completion, not an incidental log operation.
	if err != nil {
		return nil, err
	}
	_, err = c.exchange(Message{Kind: "activity-completed", ID: id, Data: data})
	return data, err
}

// diagnostic bounds private author errors before sending them to encrypted history.
func diagnostic(err error) json.RawMessage {
	message := err.Error()
	// A runaway error string cannot exhaust the controller's protocol budget.
	if len(message) > 4096 {
		message = message[:4096]
	}
	data, _ := json.Marshal(message)
	return data
}
