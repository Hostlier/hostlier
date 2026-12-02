package cloudsdk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect"
	pb "hostlier/internal/controlrpc"
	"hostlier/internal/controlrpc/controlrpcconnect"
)

// The fixture verifies the logical method, route and signed bytes in each RPC.
// The client still uses real gRPC/TLS framing and server streaming.
type sdkFixture struct {
	controlrpcconnect.UnimplementedControllerHandler
	api http.Handler
}

func newSDKServer(t *testing.T, api http.Handler) *httptest.Server {
	t.Helper()
	_, handler := controlrpcconnect.NewControllerHandler(sdkFixture{api: api})
	server := httptest.NewUnstartedServer(handler)
	server.EnableHTTP2 = true
	server.StartTLS()
	return server
}

func (f sdkFixture) reply(method, path string, headers http.Header, body []byte) ([]byte, error) {
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	r.Header = headers.Clone()
	w := httptest.NewRecorder()
	f.api.ServeHTTP(w, r)
	if w.Code != 200 {
		var result struct {
			Error struct{ Code, Message string }
		}
		_ = json.Unmarshal(w.Body.Bytes(), &result)
		err := connect.NewError(connect.CodeFailedPrecondition, errors.New(result.Error.Message))
		err.Meta().Set("hostlier-error-code", result.Error.Code)
		return nil, err
	}
	return w.Body.Bytes(), nil
}

func (f sdkFixture) Command(ctx context.Context, in *connect.Request[pb.CommandRequest]) (*connect.Response[pb.CommandReply], error) {
	data, err := f.reply(in.Msg.Method, in.Msg.Route, in.Header(), in.Msg.JsonBody)
	return connect.NewResponse(&pb.CommandReply{JsonBody: data}), err
}

func (f sdkFixture) WatchOperation(ctx context.Context, in *connect.Request[pb.EventRequest], out *connect.ServerStream[pb.Event]) error {
	data, err := f.reply("GET", "/v1/operations/"+in.Msg.OperationId+"/events", in.Header(), nil)
	if err != nil {
		return err
	}
	return out.Send(&pb.Event{Kind: "operation", JsonData: data})
}

func (f sdkFixture) WatchJob(ctx context.Context, in *connect.Request[pb.JobRequest], out *connect.ServerStream[pb.Event]) error {
	data, err := f.reply("GET", in.Msg.Route, in.Header(), nil)
	if err != nil {
		return err
	}
	return out.Send(&pb.Event{Kind: "receipt", JsonData: data})
}
