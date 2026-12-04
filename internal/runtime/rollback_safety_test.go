package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"hostlier/internal/model"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// rollbackTransport models authoritative HTTP responses without starting unrelated external services.
type rollbackTransport func(*http.Request) (*http.Response, error)

// RoundTrip passes exactly one HTTP request into the safety fixture.
func (f rollbackTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// safetyBaseRuntime provides a private in-memory HTTP edge client for rollback tests.
func safetyBaseRuntime(t *testing.T, response func(*http.Request) (int, string)) *Runtime {
	t.Helper()
	return &Runtime{options: Options{StateDir: t.TempDir()}, owner: "test", web: &http.Client{Transport: rollbackTransport(
		func(req *http.Request) (*http.Response, error) {
			status, body := response(req)
			return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}}
}

// TestK3sRollbackWaitsForCandidatePodsBeforeSourceScale observes strict single-writer handoff order.
func TestK3sRollbackWaitsForCandidatePodsBeforeSourceScale(t *testing.T) {
	// Both successful termination and failed termination must preserve the writer ordering boundary.
	for _, mode := range []string{"terminated", "wait-failed", "delete-failed"} {
		// Each attempt has an independent observed command sequence.
		t.Run(mode, func(t *testing.T) { testK3sRollbackWriterOrder(t, mode) })
	}
}

// testK3sRollbackWriterOrder models Kubernetes deletion returning before pod termination.
func testK3sRollbackWriterOrder(t *testing.T, mode string) {
	t.Helper()
	base := safetyBaseRuntime(t, rollbackNoopHTTP)
	k := &K3s{base: base}
	waited, scaled := false, false
	k.options.KubeRun =
		// Observe command ordering without allowing asynchronous pod deletion to imply absence.
		func(_ context.Context, args []string, _ []byte) ([]byte, error) {
			command := strings.Join(args, " ")
			// Normal owned-object inspection authorizes deletion but does not establish pod absence.
			if strings.Contains(command, "get ") {
				return json.Marshal(map[string]any{"metadata": map[string]any{"labels": k.base.labels("app")}})
			}
			// A failed Deployment deletion cannot authorize waiting assumptions or source reactivation.
			if strings.Contains(command, "delete deployment") && mode == "delete-failed" {
				return nil, errors.New("candidate deletion unavailable")
			}
			// Only successful pod deletion observation authorizes the subsequent source scale.
			if strings.Contains(command, "wait --for=delete pods") {
				waited = true
				// A failed wait cannot authorize old-writer reactivation.
				if mode == "wait-failed" {
					return nil, errors.New("pods still terminating")
				}
			}
			// Any earlier source resume would violate local-path single-writer semantics.
			if strings.Contains(command, "scale deployment source") {
				scaled = true
				// Source restart must follow the successful candidate-pod termination boundary.
				if !waited {
					t.Error("source scale preceded candidate pod termination")
				}
			}
			return nil, nil
		}
	spec := model.Project{Version: 1, Name: "app", Image: "nginx@sha256:" + strings.Repeat("a", 64), Port: 80, Route: "app.example.com"}
	d := &k3sDeployment{runtime: k, ctx: context.Background(), spec: spec, s: state{Apps: map[string]appRecord{}}, version: "candidate", namespace: "namespace", old: appRecord{Deployment: model.Deployment{RuntimeID: "source"}, Spec: spec}, hasOld: true, oldStopped: true}
	// Run the exact production rollback path with edge activation intentionally not yet reached.
	d.rollback()
	// Failure to observe pod deletion must prevent every source restart.
	if scaled != (mode == "terminated") {
		t.Fatalf("source scale=%v after cleanup mode=%s", scaled, mode)
	}
}

// rollbackNoopHTTP permits unrelated rollback edge cleanup without masking writer command ordering.
func rollbackNoopHTTP(*http.Request) (int, string) { return 200, `{}` }

// TestK3sV2StoppedVolumeRollbackWaitsForPodsAndEndpoints guards v2 PVC rollback order and HTTPS readiness.
func TestK3sV2StoppedVolumeRollbackWaitsForPodsAndEndpoints(t *testing.T) {
	probes := 0
	base := safetyBaseRuntime(t, func(req *http.Request) (int, string) {
		if req.URL.Host == "app.example.com" {
			probes++
			return 200, "ok"
		}
		return 200, `{}`
	})
	base.options.HealthTimeout = 5 * time.Second
	k := &K3s{base: base}
	waited, scaled := false, false
	k.options.KubeRun = func(_ context.Context, args []string, _ []byte) ([]byte, error) {
		command := strings.Join(args, " ")
		if strings.Contains(command, "get ") {
			return json.Marshal(map[string]any{"metadata": map[string]any{"labels": k.base.labels("app")}})
		}
		if strings.Contains(command, "wait --for=delete pods") {
			waited = true
		}
		if strings.Contains(command, "scale deployment source") {
			scaled = true
			if !waited {
				t.Error("v2 source scale preceded candidate pod termination")
			}
		}
		return nil, nil
	}
	spec := model.Project{Version: 2, Name: "app", Image: "nginx@sha256:" + strings.Repeat("a", 64), Port: 80, Route: "https://app.example.com", Endpoint: &model.Endpoint{Exposure: "public", Port: 80, Route: "https://app.example.com"}}
	d := &k3sDeployment{runtime: k, ctx: context.Background(), spec: spec, s: state{Apps: map[string]appRecord{}}, version: "candidate", namespace: "namespace", old: appRecord{Deployment: model.Deployment{RuntimeID: "source"}, Spec: spec}, hasOld: true, oldStopped: true}
	d.rollback()
	if !waited || !scaled || probes < 3 {
		t.Fatalf("expected pod wait, source scale and 3 readiness probes; waited=%v scaled=%v probes=%d", waited, scaled, probes)
	}
}
