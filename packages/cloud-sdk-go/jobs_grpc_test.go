package cloudsdk

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	pb "hostlier/internal/controlrpc"
	"hostlier/internal/controlrpc/controlrpcconnect"
	"hostlier/packages/cloud-sdk-go/internal/transport"
)

type provisioningRPCFixture struct {
	sdkFixture
	submissions atomic.Int32
	watches     atomic.Int32
}

func (f *provisioningRPCFixture) Command(ctx context.Context, in *connect.Request[pb.CommandRequest]) (*connect.Response[pb.CommandReply], error) {
	reply, err := f.sdkFixture.Command(ctx, in)
	if err == nil && in.Msg.Route == "/v1/provisioning" && f.submissions.Add(1) == 1 {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("accepted response lost"))
	}
	return reply, err
}
func (f *provisioningRPCFixture) WatchJob(ctx context.Context, in *connect.Request[pb.JobRequest], out *connect.ServerStream[pb.Event]) error {
	data, err := f.reply("GET", in.Msg.Route, in.Header(), nil)
	if err != nil {
		return err
	}
	if f.watches.Add(1) == 1 {
		var job Job
		_ = json.Unmarshal(data, &job)
		job.Status = "running"
		raw, _ := json.Marshal(job)
		if err := out.Send(&pb.Event{Kind: "receipt", JsonData: raw}); err != nil {
			return err
		}
		return connect.NewError(connect.CodeUnavailable, errors.New("watch interrupted"))
	}
	return out.Send(&pb.Event{Kind: "receipt", JsonData: data})
}

func TestSDKJobsUseSignedGRPCAndReconnectWithoutResubmitting(t *testing.T) {
	public, key, _ := ed25519.GenerateKey(nil)
	epoch := strings.Repeat("a", 64)
	var intent json.RawMessage
	job := Job{ID: "durable-job", Name: "acme-app", Action: "ensure", BundleDigest: strings.Repeat("b", 64), Status: "succeeded"}
	fixture := &provisioningRPCFixture{sdkFixture: sdkFixture{api: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/email/session" {
			_ = json.NewEncoder(w).Encode(map[string]string{"epoch": epoch})
			return
		}
		body, _ := io.ReadAll(r.Body)
		sum := sha256.Sum256(body)
		transcript := strings.Join([]string{"hostlier-device-v1", epoch, r.Method, r.URL.RequestURI(), r.Header.Get("X-Hostlier-Time"), r.Header.Get("X-Hostlier-Nonce"), hex.EncodeToString(sum[:])}, "\x00")
		signature, _ := base64.RawStdEncoding.DecodeString(r.Header.Get("X-Hostlier-Signature"))
		if r.Header.Get("Authorization") != "Bearer job-token" || !ed25519.Verify(public, []byte(transcript), signature) {
			t.Error("job RPC lacks device proof")
			w.WriteHeader(403)
			return
		}
		if r.Method == "POST" && r.URL.Path == "/v1/provisioning" {
			if intent != nil && string(intent) != string(body) {
				t.Error("resubmission changed the accepted intent")
			}
			intent = append(json.RawMessage(nil), body...)
		} else if r.Method != "GET" || r.URL.Path != "/v1/provisioning/"+job.ID {
			t.Errorf("unexpected route %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(job)
	})}}
	_, handler := controlrpcconnect.NewControllerHandler(fixture)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 || r.Header.Get("Content-Type") != "application/grpc" {
			t.Error("non-gRPC transport")
		}
		handler.ServeHTTP(w, r)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	runner := &apiRunner{api: transport.NewDirect(server.URL, "job-token", key, server.Client())}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	body := json.RawMessage(`{"requestId":"stable-id","action":"ensure"}`)
	if _, err := runner.SubmitJob(ctx, body); err == nil {
		t.Fatal("expected lost response")
	}
	if _, err := runner.SubmitJob(ctx, body); err != nil {
		t.Fatal(err)
	}
	var statuses []string
	if err := runner.WatchJob(ctx, job.ID, func(job Job) error { statuses = append(statuses, job.Status); return nil }); err != nil {
		t.Fatal(err)
	}
	if strings.Join(statuses, ",") != "running,succeeded" || fixture.watches.Load() != 2 || fixture.submissions.Load() != 2 {
		t.Fatal(statuses, fixture.watches.Load(), fixture.submissions.Load())
	}
	if _, err := runner.GetJob(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
}
