package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	pb "hostlier/internal/controlrpc"
)

// discardOperationEvent acknowledges fixture events without altering their cursor or payload.
func discardOperationEvent(OperationEvent) error { return nil }

func logMessage(sequence uint64) *pb.Event {
	return &pb.Event{Kind: "log", Cursor: fmt.Sprintf("job:%d", sequence), JsonData: []byte(fmt.Sprintf(`{"operationId":"job","sequence":%d,"message":"[REDACTED]"}`, sequence))}
}

func statusMessage(status string) *pb.Event {
	return &pb.Event{Kind: "operation", JsonData: []byte(`{"id":"job","status":"` + status + `"}`)}
}

func watchClient(t *testing.T, svc *fakeController, wrap func(http.Handler) http.Handler, token string) *Client {
	t.Helper()
	server, ca := grpcServer(t, svc, wrap)
	c, err := New(Options{URL: server.URL, CAFile: ca, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestStreamSemanticResponsesDoNotRetry protects authorization and protocol boundaries.
func TestStreamSemanticResponsesDoNotRetry(t *testing.T) {
	for _, code := range []connect.Code{connect.CodeInvalidArgument, connect.CodeUnauthenticated, connect.CodePermissionDenied, connect.CodeNotFound, connect.CodeFailedPrecondition, connect.CodeInternal} {
		var calls atomic.Int32
		c := watchClient(t, &fakeController{watchOperation: func(context.Context, *connect.Request[pb.EventRequest], *connect.ServerStream[pb.Event]) error {
			calls.Add(1)
			return controllerError(code, "DENIED", "Request denied")
		}}, nil, "private-token")
		err := c.WatchOperation(context.Background(), "job", "", discardOperationEvent)
		if err == nil || calls.Load() != 1 {
			t.Fatalf("code %v was retried or accepted (calls=%d)", code, calls.Load())
		}
	}
}

// TestTransientStreamFailuresReconnect retries unavailable controllers and dropped streams.
func TestTransientStreamFailuresReconnect(t *testing.T) {
	var calls atomic.Int32
	c := watchClient(t, &fakeController{watchOperation: func(_ context.Context, _ *connect.Request[pb.EventRequest], out *connect.ServerStream[pb.Event]) error {
		if calls.Add(1) == 1 {
			return connect.NewError(connect.CodeUnavailable, errors.New("controller restarting"))
		}
		return out.Send(statusMessage("succeeded"))
	}}, nil, "")
	if err := c.WatchOperation(context.Background(), "job", "", discardOperationEvent); err != nil || calls.Load() != 2 {
		t.Fatalf("unavailable stream did not resume: %v calls=%d", err, calls.Load())
	}
}

// TestStreamRejectsInvalidTLSWithoutRetry keeps certificate failures permanent.
func TestStreamRejectsInvalidTLSWithoutRetry(t *testing.T) {
	var calls atomic.Int32
	server, _ := grpcServer(t, &fakeController{watchOperation: func(context.Context, *connect.Request[pb.EventRequest], *connect.ServerStream[pb.Event]) error {
		calls.Add(1)
		return nil
	}}, nil)
	c, err := New(Options{URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err = c.WatchOperation(ctx, "job", "", discardOperationEvent); err == nil || errors.Is(err, context.DeadlineExceeded) || calls.Load() != 0 {
		t.Fatalf("untrusted certificate was retried or accepted: %v", err)
	}
}

// TestWatchRejectsMalformedResumeBeforeNetwork prevents a cross-operation cursor from reaching transport.
func TestWatchRejectsMalformedResumeBeforeNetwork(t *testing.T) {
	var calls atomic.Int32
	c := watchClient(t, &fakeController{watchOperation: func(context.Context, *connect.Request[pb.EventRequest], *connect.ServerStream[pb.Event]) error {
		calls.Add(1)
		return nil
	}}, nil, "")
	err := c.WatchOperation(context.Background(), "job", "other:1", discardOperationEvent)
	if !eventErrorCode(err, "INVALID_EVENT_CURSOR") || calls.Load() != 0 {
		t.Fatal("malformed cursor reached controller")
	}
}

// TestConsumerEOFFailureDoesNotReconnect keeps an output EOF distinct from a transport EOF.
func TestConsumerEOFFailureDoesNotReconnect(t *testing.T) {
	for _, failure := range []error{io.EOF, fmt.Errorf("output closed: %w", io.EOF)} {
		var calls atomic.Int32
		c := watchClient(t, &fakeController{watchOperation: func(_ context.Context, _ *connect.Request[pb.EventRequest], out *connect.ServerStream[pb.Event]) error {
			calls.Add(1)
			return out.Send(logMessage(1))
		}}, nil, "")
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := c.WatchOperation(ctx, "job", "", func(OperationEvent) error { return failure })
		cancel()
		if err != failure || calls.Load() != 1 {
			t.Fatalf("consumer EOF triggered a reconnect: %v calls=%d", err, calls.Load())
		}
	}
}

// TestWatchOperationReconnectsWithConsumedCursor checks resume cursors and duplicate suppression end to end.
func TestWatchOperationReconnectsWithConsumedCursor(t *testing.T) {
	var calls atomic.Int32
	logs := 0
	c := watchClient(t, &fakeController{watchOperation: func(_ context.Context, r *connect.Request[pb.EventRequest], out *connect.ServerStream[pb.Event]) error {
		if r.Header().Get("Authorization") != "Bearer fixture-token" || r.Msg.OperationId != "job" {
			t.Error("unsafe stream request")
		}
		if calls.Add(1) == 1 {
			if r.Msg.Cursor != "" {
				t.Error("unexpected initial cursor")
			}
			if err := out.Send(statusMessage("running")); err != nil {
				return err
			}
			if err := out.Send(logMessage(1)); err != nil {
				return err
			}
			return connect.NewError(connect.CodeUnavailable, errors.New("stream rotated"))
		}
		if r.Msg.Cursor != "job:1" {
			t.Errorf("incorrect reconnect cursor %q", r.Msg.Cursor)
		}
		for _, e := range []*pb.Event{logMessage(1), logMessage(2), statusMessage("succeeded")} {
			if err := out.Send(e); err != nil {
				return err
			}
		}
		return nil
	}}, nil, "fixture-token")
	err := c.WatchOperation(context.Background(), "job", "", func(event OperationEvent) error {
		if event.Event == "log" {
			logs++
		}
		return nil
	})
	if err != nil || calls.Load() != 2 || logs != 2 {
		t.Fatalf("reconnect failed: %v, requests=%d, logs=%d", err, calls.Load(), logs)
	}
}

// TestWatchCancellationNeverCancelsServer checks local cancellation between stream messages.
func TestWatchCancellationNeverCancelsServer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	c := watchClient(t, &fakeController{watchOperation: func(_ context.Context, _ *connect.Request[pb.EventRequest], out *connect.ServerStream[pb.Event]) error {
		calls.Add(1)
		return out.Send(logMessage(1))
	}}, nil, "")
	err := c.WatchOperation(ctx, "job", "", func(OperationEvent) error { cancel(); return nil })
	if !errors.Is(err, context.Canceled) || calls.Load() != 1 {
		t.Fatalf("unexpected cancellation: %v, requests=%d", err, calls.Load())
	}
}

// TestOperationFramesRejectInvalidIdentity keeps malformed identity and lifecycle data out of consumers.
func TestOperationFramesRejectInvalidIdentity(t *testing.T) {
	cases := []operationFrame{
		{event: "unknown", data: []string{"{}"}},
		{event: "log", id: "other:1", hasID: true, data: []string{`{"operationId":"job","sequence":1}`}},
		{event: "log", id: "job:1", hasID: true, data: []string{`{"operationId":"job","sequence":2}`}},
		{event: "log", data: []string{`{"operationId":"job","sequence":1}`}},
		{event: "log", id: "job:01", hasID: true, data: []string{`{"operationId":"job","sequence":1}`}},
		{event: "operation", data: []string{`{"id":"other","status":"succeeded"}`}},
		{event: "operation", data: []string{`{"id":"job","status":"unrecognized"}`}},
		{event: "reset", data: []string{`{"reason":"unknown"}`}},
		{event: "operation", id: "job:1", hasID: true, data: []string{"{}"}},
		{event: "log", id: "job:1", hasID: true, data: []string{"not-json-secret"}},
		{event: "log", id: "job:1", hasID: true, data: []string{strings.Repeat("x", MaxOperationFrameBytes+1)}},
	}
	for _, frame := range cases {
		consumed := false
		watch := &operationWatch{operationID: "job", consume: func(OperationEvent) error { consumed = true; return nil }}
		err := watch.consumeFrame(frame)
		if err == nil || consumed || watch.cursor != "" || strings.Contains(err.Error(), "not-json-secret") {
			t.Fatal("invalid event was consumed or leaked its contents")
		}
	}
}

// TestOperationConsumerFailureDoesNotAcknowledge preserves replay after an output consumer fails.
func TestOperationConsumerFailureDoesNotAcknowledge(t *testing.T) {
	failure := errors.New("output failed")
	watch := &operationWatch{operationID: "job", consume: func(OperationEvent) error { return failure }}
	err := watch.consumeFrame(operationFrame{event: "log", id: "job:1", hasID: true, data: []string{`{"operationId":"job","sequence":1}`}})
	if !errors.Is(err, failure) || watch.sequence != 0 || watch.cursor != "" {
		t.Fatal("failed consumer advanced resume state")
	}
}

// TestStatusWatchReconnectsToCompleteSnapshots proves an invalid snapshot never replaces acknowledged state.
func TestStatusWatchReconnectsToCompleteSnapshots(t *testing.T) {
	var calls atomic.Int32
	seen := 0
	stop := errors.New("consumer finished")
	c := watchClient(t, &fakeController{watchStatus: func(_ context.Context, r *connect.Request[pb.StatusRequest], out *connect.ServerStream[pb.Event]) error {
		if r.Header().Get("Authorization") != "Bearer credential" {
			t.Error("status authority missing")
		}
		if calls.Add(1) == 1 {
			return connect.NewError(connect.CodeUnavailable, errors.New("rotating"))
		}
		return out.Send(&pb.Event{Kind: "snapshot", JsonData: []byte(`{"id":"epoch:2","applications":[],"operations":[]}`)})
	}}, nil, "credential")
	err := c.WatchStatus(context.Background(), func(event StatusEvent) error {
		if event.Snapshot != nil {
			seen++
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) || calls.Load() != 2 || seen != 1 {
		t.Fatalf("calls=%d samples=%d err=%v", calls.Load(), seen, err)
	}
}

// TestStatusWatchStopsOnRevokedCredentials ensures semantic failures do not loop forever.
func TestStatusWatchStopsOnRevokedCredentials(t *testing.T) {
	var calls atomic.Int32
	c := watchClient(t, &fakeController{watchStatus: func(context.Context, *connect.Request[pb.StatusRequest], *connect.ServerStream[pb.Event]) error {
		calls.Add(1)
		return controllerError(connect.CodeUnauthenticated, "UNAUTHORIZED", "Authentication required")
	}}, nil, "")
	err := c.WatchStatus(context.Background(), func(StatusEvent) error { return nil })
	if !eventErrorCode(err, "UNAUTHORIZED") || calls.Load() != 1 {
		t.Fatal("revoked status client retried", err)
	}
}

// TestStatusFrameBoundsAndConsumerEOF preserves snapshot bounds and acknowledgement guarantees.
func TestStatusFrameBoundsAndConsumerEOF(t *testing.T) {
	valid := operationFrame{event: "snapshot", data: []string{`{"id":"epoch:1","applications":[],"operations":[]}`}}
	err := consumeStatusFrame(valid, func(StatusEvent) error { return io.EOF })
	var delivery *eventConsumerFailure
	if !errors.As(err, &delivery) {
		t.Fatal("consumer EOF lost identity")
	}
	err = consumeStatusFrame(operationFrame{event: "snapshot", data: []string{strings.Repeat("x", MaxOperationFrameBytes+1)}}, func(StatusEvent) error { return nil })
	if !eventErrorCode(err, "EVENT_LIMIT") {
		t.Fatal("oversized status frame accepted", err)
	}
}
