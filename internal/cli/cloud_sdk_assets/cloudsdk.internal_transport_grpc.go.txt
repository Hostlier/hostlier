package transport

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"connectrpc.com/connect"
	pb "hostlier/internal/controlrpc"
)

// RPCPrefix is the gRPC service path prefix on the Hostlier controller.
const RPCPrefix = "/hostlier.control.v1.Controller/"

func (c *Client) command(ctx context.Context, r *http.Request, data []byte, output any) error {
	call := connect.NewRequest(&pb.CommandRequest{Method: r.Method, Route: r.URL.RequestURI(), JsonBody: data})
	for name, values := range r.Header {
		call.Header()[name] = values
	}
	api := connect.NewClient[pb.CommandRequest, pb.CommandReply](c.http, c.origin+RPCPrefix+"Command", connect.WithGRPC(), connect.WithReadMaxBytes(4*MaxDocument+1024))
	reply, err := api.CallUnary(ctx, call)
	if err != nil {
		return rpcError(ctx, err)
	}
	if len(reply.Msg.JsonBody) > 4*MaxDocument {
		return errors.New("controller response too large")
	}
	if output != nil {
		return json.Unmarshal(reply.Msg.JsonBody, output)
	}
	return nil
}

func rpcError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var rpc *connect.Error
	if errors.As(err, &rpc) {
		if code := rpc.Meta().Get("hostlier-error-code"); code != "" {
			return &Failure{Code: code, Message: rpc.Message()}
		}
	}
	var certificate *tls.CertificateVerificationError
	if errors.As(err, &certificate) {
		return &Failure{Code: "TLS", Message: "Cannot verify controller HTTPS certificate", Cause: err}
	}
	code := "CONTROLLER"
	if connect.CodeOf(err) == connect.CodeUnavailable || pb.IsTransportInterruption(err) {
		code = "CONNECTION"
	}
	return &Failure{Code: code, Message: "Hostlier controller gRPC request failed", Cause: err}
}

// Await observes an operation or receipt stream until a terminal state arrives.
// Reconnecting observes the original receipt without replaying mutations.
func (c *Client) Await(ctx context.Context, kind, id, path string, output any) error {
	var cursor string
	for {
		terminal, err := c.subscribe(ctx, kind, id, path, &cursor)
		if err == nil && terminal != nil {
			return json.Unmarshal(terminal, output)
		}
		var failure *Failure
		if err != nil && (!errors.As(err, &failure) || failure.Code != "CONNECTION") {
			return err
		}
		if err := Pause(ctx); err != nil {
			return err
		}
	}
}

func (c *Client) subscribe(ctx context.Context, kind, id, path string, cursor *string) ([]byte, error) {
	logical, err := http.NewRequestWithContext(ctx, "GET", c.origin+path, nil)
	if err != nil {
		return nil, err
	}
	if err = c.sign(logical, nil); err != nil {
		return nil, err
	}
	transport := *c.http
	transport.Timeout = 0
	var stream *connect.ServerStreamForClient[pb.Event]
	if kind == "operation" {
		call := connect.NewRequest(&pb.EventRequest{OperationId: id, Cursor: *cursor})
		for k, v := range logical.Header {
			call.Header()[k] = v
		}
		api := connect.NewClient[pb.EventRequest, pb.Event](&transport, c.origin+RPCPrefix+"WatchOperation", connect.WithGRPC(), connect.WithReadMaxBytes(4*MaxDocument+1024))
		stream, err = api.CallServerStream(ctx, call)
	} else {
		call := connect.NewRequest(&pb.JobRequest{Route: path})
		for k, v := range logical.Header {
			call.Header()[k] = v
		}
		api := connect.NewClient[pb.JobRequest, pb.Event](&transport, c.origin+RPCPrefix+"WatchJob", connect.WithGRPC(), connect.WithReadMaxBytes(4*MaxDocument+1024))
		stream, err = api.CallServerStream(ctx, call)
	}
	if err != nil {
		return nil, rpcError(ctx, err)
	}
	defer stream.Close()
	for stream.Receive() {
		event := stream.Msg()
		switch event.Kind {
		case "heartbeat", "reset":
			continue
		case "log":
			if kind != "operation" || !strings.HasPrefix(event.Cursor, id+":") {
				return nil, errors.New("invalid log cursor")
			}
			*cursor = event.Cursor
		default:
			var state struct{ ID, Status string }
			if event.Kind != kind || json.Unmarshal(event.JsonData, &state) != nil || state.ID != id || state.Status == "" {
				return nil, errors.New("invalid controller watch event")
			}
			switch state.Status {
			case "queued", "running", "pending", "accepted":
			default:
				return event.JsonData, nil
			}
		}
	}
	if err := stream.Err(); err != nil {
		return nil, rpcError(ctx, err)
	}
	return nil, nil
}

// OperationRoute returns the controller watch route for an operation ID.
func OperationRoute(id string) string { return "/v1/operations/" + url.PathEscape(id) + "/events" }

// WatchReceipt streams receipt payloads from WatchJob and reconnects after
// transport interruptions without resubmitting work.
func (c *Client) WatchReceipt(ctx context.Context, path string, handle func(raw json.RawMessage, changed bool) (terminal bool, err error)) error {
	var previous []byte
	for {
		terminal, err := c.watchReceiptOnce(ctx, path, &previous, handle)
		if err == nil && terminal {
			return nil
		}
		var failure *Failure
		if err != nil && (!errors.As(err, &failure) || failure.Code != "CONNECTION") {
			return err
		}
		if err := Pause(ctx); err != nil {
			return err
		}
	}
}

func (c *Client) watchReceiptOnce(ctx context.Context, path string, previous *[]byte, handle func(json.RawMessage, bool) (bool, error)) (bool, error) {
	logical, err := http.NewRequestWithContext(ctx, "GET", c.origin+path, nil)
	if err != nil {
		return false, err
	}
	if err := c.sign(logical, nil); err != nil {
		return false, err
	}
	transport := *c.http
	transport.Timeout = 0
	call := connect.NewRequest(&pb.JobRequest{Route: path})
	for key, values := range logical.Header {
		call.Header()[key] = values
	}
	api := connect.NewClient[pb.JobRequest, pb.Event](&transport, c.origin+RPCPrefix+"WatchJob", connect.WithGRPC(), connect.WithReadMaxBytes(4*MaxDocument+1024))
	stream, err := api.CallServerStream(ctx, call)
	if err != nil {
		return false, rpcError(ctx, err)
	}
	defer stream.Close()
	for stream.Receive() {
		event := stream.Msg()
		if event.Kind == "heartbeat" || event.Kind == "reset" {
			continue
		}
		if event.Kind != "receipt" {
			return false, errors.New("invalid provisioning watch event")
		}
		changed := !bytes.Equal(*previous, event.JsonData)
		terminal, err := handle(event.JsonData, changed)
		if err != nil {
			return false, err
		}
		if changed {
			*previous = append((*previous)[:0], event.JsonData...)
		}
		if terminal {
			return true, nil
		}
	}
	if err := stream.Err(); err != nil {
		return false, rpcError(ctx, err)
	}
	return false, nil
}
