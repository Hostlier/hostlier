package workflowkit

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"
)

// startServePipes runs program.Serve against in-memory pipes and returns the controller-side wire and completion channel.
func startServePipes(t *testing.T, program *Program) (*Wire, *io.PipeWriter, <-chan error) {
	t.Helper()
	workerIn, controllerOut := io.Pipe()
	controllerIn, workerOut := io.Pipe()
	// Ensure both pipe pairs close so no goroutine can linger if an assertion fails early.
	t.Cleanup(func() {
		workerIn.Close()
		controllerOut.Close()
		controllerIn.Close()
		workerOut.Close()
	})
	done := make(chan error, 1)
	// Run the worker loop concurrently while the test drives the controller side of the wire.
	go func() {
		err := program.Serve(context.Background(), workerIn, workerOut)
		workerOut.Close()
		done <- err
	}()
	return NewWire(controllerIn, controllerOut), controllerOut, done
}

// TestServeRetriesHelloAfterDroppedFirstFrame simulates CRI attach dropping the first stdout hello frame.
func TestServeRetriesHelloAfterDroppedFirstFrame(t *testing.T) {
	original := helloRetryInterval
	helloRetryInterval = 10 * time.Millisecond
	// Restore the production retry interval after this test completes.
	t.Cleanup(func() { helloRetryInterval = original })

	// Echo raw input back as the terminal workflow output once handshake completes.
	echoRun := func(_ *Context, raw json.RawMessage) (any, error) {
		return map[string]any{"echo": json.RawMessage(raw)}, nil
	}
	program, err := BuildWorkflow(Definition{Name: "retry-demo", Version: "v1", Run: echoRun})
	// Build a valid workflow definition before exercising wire framing.
	if err != nil {
		t.Fatal(err)
	}
	wire, controllerOut, done := startServePipes(t, program)
	// Deliver start immediately, matching how the controller pre-buffers start before attach finishes.
	if err := wire.Write(Reply{Action: "start", RunID: "run-1", Data: json.RawMessage(`{"n":2}`)}); err != nil {
		t.Fatal(err)
	}
	assertHelloRetrySequence(t, wire, controllerOut, done)
}

// assertHelloRetrySequence drops the first hello, accepts the retry, and verifies clean workflow completion.
func assertHelloRetrySequence(t *testing.T, wire *Wire, controllerOut *io.PipeWriter, done <-chan error) {
	t.Helper()
	var dropped, retried Message
	// Read and drop the first hello without replying to simulate an unwired CRI stdout listener.
	if err := wire.Read(&dropped); err != nil || dropped.Kind != "hello" {
		t.Fatalf("expected initial hello, got %+v err=%v", dropped, err)
	}
	// The worker must re-emit hello on its retry interval until ready arrives.
	if err := wire.Read(&retried); err != nil || retried.Kind != "hello" || retried.Name != "retry-demo" || retried.Version != "v1" {
		t.Fatalf("expected retried hello, got %+v err=%v", retried, err)
	}
	// Acknowledge the retried hello so orchestration proceeds on Attempt 1.
	if err := wire.Write(Reply{Action: "ready"}); err != nil {
		t.Fatal(err)
	}
	assertFinishedAck(t, wire, controllerOut, done)
}

// assertFinishedAck reads the terminal finished frame, sends saved, and confirms clean Serve exit.
func assertFinishedAck(t *testing.T, wire *Wire, controllerOut *io.PipeWriter, done <-chan error) {
	t.Helper()
	var finished Message
	// Confirm orchestration completed and sent its terminal finished frame.
	if err := wire.Read(&finished); err != nil || finished.Kind != "finished" {
		t.Fatalf("expected finished frame, got %+v err=%v", finished, err)
	}
	// Acknowledge completion and close stdin like the real controller.
	if err := wire.Write(Reply{Action: "saved"}); err != nil {
		t.Fatal(err)
	}
	controllerOut.Close()
	// Worker must exit cleanly after receiving the final saved reply.
	if err := <-done; err != nil {
		t.Fatalf("worker Serve failed: %v", err)
	}
}

// TestServeHandshakeRejectsUnexpectedReply ensures non-ready or error replies abort before user code runs.
func TestServeHandshakeRejectsUnexpectedReply(t *testing.T) {
	ran := false
	// Track whether orchestration ever executes after a rejected handshake.
	trackRun := func(_ *Context, _ json.RawMessage) (any, error) {
		ran = true
		return nil, nil
	}
	program, err := BuildWorkflow(Definition{Name: "reject-demo", Version: "v1", Run: trackRun})
	// Build a valid workflow definition before testing handshake rejection.
	if err != nil {
		t.Fatal(err)
	}
	wire, controllerOut, done := startServePipes(t, program)
	// Send a valid start frame before returning an invalid handshake reply.
	if err := wire.Write(Reply{Action: "start", RunID: "run-2", Data: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	var hello Message
	// Consume the worker's initial hello before replying with an unexpected action.
	if err := wire.Read(&hello); err != nil || hello.Kind != "hello" {
		t.Fatalf("expected hello, got %+v err=%v", hello, err)
	}
	// Reply with a non-ready action to verify strict handshake validation.
	if err := wire.Write(Reply{Action: "execute"}); err != nil {
		t.Fatal(err)
	}
	controllerOut.Close()
	// Serve must return an error and never invoke Run on a rejected handshake.
	if err := <-done; err == nil || ran {
		t.Fatalf("expected handshake error without running workflow, got err=%v ran=%v", err, ran)
	}
}
