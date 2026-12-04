package runtime

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hostlier/internal/model"
)

// The public request is never a readiness probe. Two cold POSTs share one
// start, each body is delivered once, and a long request holds capacity open.
func TestIdleGatewayColdRequestsAndRestart(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	waking, ready := make(chan struct{}), make(chan struct{})
	var bodies, wakes, stops atomic.Int32
	backend := idleBackend(t, &bodies, started, release)
	defer backend.Close()
	r := &Runtime{options: Options{StateDir: t.TempDir()}}
	a := appRecord{Deployment: model.Deployment{Name: "web", Status: "running", RuntimeID: "container"}, Spec: model.Project{Name: "web", Route: "web.example.test", SleepAfter: "1s"}, OperationID: "revision", Upstream: strings.TrimPrefix(backend.URL, "http://")}
	// Seed the committed revision before exercising a timer transition.
	if err := r.save(state{Apps: map[string]appRecord{"web": a}}); err != nil {
		t.Fatal(err)
	}
	entry := &idleRoute{name: a.Name, host: "web.example.test", path: "/", operation: a.OperationID, upstream: a.Upstream, after: time.Second, last: time.Now().Add(-time.Hour)}
	g := &idleGateway{runtime: r, ctx: context.Background(), routes: map[string][]*idleRoute{"web.example.test": {entry}}}
	g.scale = testScale(&wakes, &stops, waking, ready)
	restoreSleepingEntry(t, g, a, stops.Load)
	done := coldRequests(g)
	waitSignal(t, waking, "wake did not start")
	// No customer request may reach the backend during readiness.
	if bodies.Load() != 0 {
		t.Fatal("forwarded before readiness")
	}
	close(ready)
	waitSignal(t, started, "first request was lost")
	g.tick()
	close(release)
	checkResponses(t, done)
	// The observed call counts distinguish a single shared start from retries or request replay.
	if bodies.Load() != 2 || wakes.Load() != 1 || stops.Load() != 1 {
		t.Fatalf("bodies=%d wake=%d sleep=%d", bodies.Load(), wakes.Load(), stops.Load())
	}
	// A restart must not reapply a sleep intent that was successfully woken.
	if readSleeping(t, r) {
		t.Fatal("restart would restore stale sleep state")
	}
}

// Rebuild the transient route from the intent that survived an automatic stop.
func restoreSleepingEntry(t *testing.T, g *idleGateway, a appRecord, stops func() int32) {
	g.tick()
	// Verify the timer performed both the durable and external halves of sleep.
	if !readSleeping(t, g.runtime) || stops() != 1 {
		t.Fatal("sleep intent not retained")
	}
	g.routes["web.example.test"] = []*idleRoute{{name: a.Name, host: "web.example.test", path: "/", operation: a.OperationID, upstream: a.Upstream, after: time.Second, sleeping: true}}
}

// Read the persisted intent independently of the in-memory route.
func readSleeping(t *testing.T, r *Runtime) bool {
	t.Helper()
	s, err := r.read()
	// A missing state file is not evidence of a successful transition.
	if err != nil {
		t.Fatal(err)
	}
	return s.Apps["web"].IdleSleeping
}

// Bound synchronization failures so a regression cannot hang the suite.
func waitSignal(t *testing.T, c <-chan struct{}, message string) {
	t.Helper()
	// Wait for the expected fixture boundary or report the missing event.
	select {
	// The worker reached its readiness boundary.
	case <-c:
	// A missing event indicates a lost request or deadlock.
	case <-time.After(3 * time.Second):
		t.Fatal(message)
	}
}

// Start concurrent non-idempotent requests through the real proxy handler.
func coldRequests(g *idleGateway) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 2)
	// Both callers arrive while the same service is asleep.
	for i := 0; i < 2; i++ {
		// Give each request its own body, response writer and goroutine.
		go func() {
			req := httptest.NewRequest("POST", "http://web.example.test/work?q=1", strings.NewReader("payload"))
			out := httptest.NewRecorder()
			g.ServeHTTP(out, req)
			done <- out
		}()
	}
	return done
}

// Require one completed response per original request.
func checkResponses(t *testing.T, done <-chan *httptest.ResponseRecorder) {
	// Each caller should observe its own backend response.
	for i := 0; i < 2; i++ {
		result := <-done
		// A probe response or an intermediate 503 is not a successful cold request.
		if result.Code != 200 || result.Body.String() != "completed" {
			t.Fatal(result)
		}
	}
}

// Hold responses open long enough for an idle scan to encounter active requests.
func idleBackend(t *testing.T, bodies *atomic.Int32, started chan struct{}, release chan struct{}) *httptest.Server {
	// Capture the method, path and body at the real HTTP destination.
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		// Preserve POST semantics, query parameters and body.
		if r.Method != "POST" || string(body) != "payload" || r.URL.RequestURI() != "/work?q=1" {
			t.Error("request was changed")
		}
		// Notify the test only once while both streams remain open.
		if bodies.Add(1) == 1 {
			close(started)
		}
		<-release
		fmt.Fprint(w, "completed")
	}))
}

// Control readiness independently of the arriving requests.
func testScale(wakes, stops *atomic.Int32, waking, ready chan struct{}) func(context.Context, appRecord, bool) (string, error) {
	// Count simulated runtime starts and stops.
	return func(_ context.Context, app appRecord, awake bool) (string, error) {
		// Pause the shared wake until the test releases readiness.
		if awake {
			// A duplicate wake increments the counter without closing a channel twice.
			if wakes.Add(1) == 1 {
				close(waking)
			}
			<-ready
		} else {
			stops.Add(1)
		}
		return app.Upstream, nil
	}
}

// TestIdleK3sCapacity exercises scale, rollout and private readiness against a Kubernetes command fixture.
func TestIdleK3sCapacity(t *testing.T) {
	f, s := newHPAFixture(t)
	app := s.Apps["app"]
	// A live HTTP server confirms the Service path independently of the CLI fixture.
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer service.Close()
	app.Upstream = strings.TrimPrefix(service.URL, "http://")
	var scales []string
	// Kubernetes object reads use the fixture's stored ownership labels.
	f.runtime.options.KubeRun = func(ctx context.Context, args []string, input []byte) ([]byte, error) {
		// Observe the exact requested replica count.
		if slices.Contains(args, "scale") {
			scales = append(scales, args[len(args)-1])
			return nil, nil
		}
		// The simulated rollout is ready while the private HTTP probe is real.
		if slices.Contains(args, "rollout") {
			return nil, nil
		}
		return f.run(ctx, args, input)
	}
	// The same revision loses all Pods, then regains one ready backend.
	for _, awake := range []bool{false, true} {
		// Both stop and wake must finish before verifying the recorded actions.
		if _, err := f.runtime.idleCapacity(context.Background(), app, awake); err != nil {
			t.Fatal(err)
		}
	}
	// Scale must never select the previous version or any other replica count.
	if !slices.Equal(scales, []string{"--replicas=0", "--replicas=1"}) {
		t.Fatal(scales)
	}
	delete(f.objects, "deployment/version")
	// Missing ownership cannot authorize another write.
	if _, err := f.runtime.idleCapacity(context.Background(), app, false); err == nil || len(scales) != 2 {
		t.Fatal("scaled a missing deployment")
	}
}

// TestIdleWakeFailureRetries ensures a failed first start does not consume a POST or wedge future wakes.
func TestIdleWakeFailureRetries(t *testing.T) {
	var posts, starts atomic.Int32
	// Only the successful request should reach the backend.
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	defer backend.Close()
	r := &Runtime{options: Options{StateDir: t.TempDir()}}
	a := appRecord{Deployment: model.Deployment{Name: "web", Status: "running"}, Spec: model.Project{Route: "web.example.test", SleepAfter: "1m"}, OperationID: "first", IdleSleeping: true, Upstream: strings.TrimPrefix(backend.URL, "http://")}
	// Restore a sleeping revision with no assumption that its old backend is ready.
	if err := r.save(state{Apps: map[string]appRecord{"web": a}}); err != nil {
		t.Fatal(err)
	}
	g := &idleGateway{runtime: r, ctx: context.Background(), routes: map[string][]*idleRoute{}}
	host, entry, err := g.route(a)
	// Build the same route that daemon startup would restore.
	if err != nil {
		t.Fatal(err)
	}
	g.routes[host] = []*idleRoute{entry}
	// The first start fails after a partial runtime transition.
	g.scale = func(_ context.Context, _ appRecord, awake bool) (string, error) {
		// Force one readiness failure before the retry succeeds.
		if awake && starts.Add(1) == 1 {
			return "", errors.New("not ready")
		}
		return a.Upstream, nil
	}
	// Each response belongs to one distinct incoming POST.
	for _, code := range []int{http.StatusServiceUnavailable, http.StatusCreated} {
		reply := httptest.NewRecorder()
		g.ServeHTTP(reply, httptest.NewRequest("POST", "http://"+host+"/write", strings.NewReader("once")))
		// A failed wake must be visible to the original caller.
		if reply.Code != code {
			t.Fatalf("want %d, got %d", code, reply.Code)
		}
	}
	// Retried readiness must not replay the failed request.
	if posts.Load() != 1 || readSleeping(t, r) {
		t.Fatal("unexpected request replay or stale sleep intent")
	}
}

// TestIdleGatewayPathPrefixRouting verifies longest-segment-prefix matching and stripPrefix on one host.
func TestIdleGatewayPathPrefixRouting(t *testing.T) {
	resize := staticIdleBackend(t, "resize")
	defer resize.Close()
	email := staticIdleBackend(t, "email")
	defer email.Close()
	root := staticIdleBackend(t, "root")
	defer root.Close()
	r := &Runtime{options: Options{StateDir: t.TempDir()}}
	apps := map[string]appRecord{
		"resize": {Deployment: model.Deployment{Name: "resize", Status: "running"}, Spec: model.Project{Name: "resize", Route: "api.example.test/fn/resize", SleepAfter: "1m", Proxy: &model.Proxy{StripPrefix: true}}, OperationID: "op-r", Upstream: strings.TrimPrefix(resize.URL, "http://")},
		"email":  {Deployment: model.Deployment{Name: "email", Status: "running"}, Spec: model.Project{Name: "email", Route: "api.example.test/fn/email", SleepAfter: "1m"}, OperationID: "op-e", Upstream: strings.TrimPrefix(email.URL, "http://")},
		"root":   {Deployment: model.Deployment{Name: "root", Status: "running"}, Spec: model.Project{Name: "root", Route: "api.example.test", SleepAfter: "1m"}, OperationID: "op-root", Upstream: strings.TrimPrefix(root.URL, "http://")},
	}
	g := newPublishedTestGateway(t, r, apps)
	// Verify each URL routes to its exact longest segment prefix without partial-segment collisions.
	cases := []struct{ path, want string }{
		{"/fn/resize", "resize:/"},
		{"/fn/resize/thumb", "resize:/thumb"},
		{"/fn/email/send", "email:/fn/email/send"},
		{"/fn/resize-v2", "root:/fn/resize-v2"},
		{"/status", "root:/status"},
	}
	// Send one request per route case and confirm backend identity and stripped/preserved path.
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		g.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://api.example.test"+tc.path, nil))
		// Every valid path must reach the expected backend with the expected path.
		if rec.Code != http.StatusOK || rec.Body.String() != tc.want {
			t.Fatalf("%s: got %d %q, want %q", tc.path, rec.Code, rec.Body.String(), tc.want)
		}
	}
}

// TestIdleGatewayBearerAuthPreventsUnauthorizedWake confirms invalid tokens never wake sleeping functions.
func TestIdleGatewayBearerAuthPreventsUnauthorizedWake(t *testing.T) {
	var wakes atomic.Int32
	backend := staticIdleBackend(t, "fn")
	defer backend.Close()
	r := &Runtime{options: Options{StateDir: t.TempDir()}}
	r.setIdleAuthSecret("secret-fn", "top-secret-token")
	app := appRecord{
		Deployment:   model.Deployment{Name: "secret-fn", Status: "running"},
		Spec:         model.Project{Version: 2, Kind: model.FunctionKind, Name: "secret-fn", Route: "api.example.test/fn/secure", SleepAfter: "1m", Auth: &model.FunctionAuth{Mode: "bearer", Secret: "fn-token"}},
		OperationID:  "rev-1",
		IdleSleeping: true,
		Upstream:     strings.TrimPrefix(backend.URL, "http://"),
	}
	g := newPublishedTestGateway(t, r, map[string]appRecord{"secret-fn": app})
	// Count every wake transition triggered by incoming requests.
	g.scale = func(_ context.Context, a appRecord, awake bool) (string, error) {
		// Record only wake operations.
		if awake {
			wakes.Add(1)
		}
		return a.Upstream, nil
	}
	// Missing and wrong Bearer headers must return 401 without waking the sleeping container.
	for _, header := range []string{"", "Bearer wrong-token", "Basic abc"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "http://api.example.test/fn/secure", strings.NewReader(`{}`))
		// Attach Authorization only when the test case specifies one.
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		g.ServeHTTP(rec, req)
		// Unauthorized requests must fail with 401 before touching capacity.
		if rec.Code != http.StatusUnauthorized || wakes.Load() != 0 {
			t.Fatalf("header=%q: code=%d wakes=%d", header, rec.Code, wakes.Load())
		}
	}
	// A valid Bearer token wakes the sleeping function once and forwards the request.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "http://api.example.test/fn/secure", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer top-secret-token")
	g.ServeHTTP(rec, req)
	// Authorized traffic must trigger exactly one wake and return HTTP 200.
	if rec.Code != http.StatusOK || wakes.Load() != 1 {
		t.Fatalf("valid bearer failed: code=%d wakes=%d body=%q", rec.Code, wakes.Load(), rec.Body.String())
	}
}

// TestIdleGatewayHMACAuthAndBodyPreservation verifies HMAC-SHA256 before wake and intact body delivery.
func TestIdleGatewayHMACAuthAndBodyPreservation(t *testing.T) {
	var wakes atomic.Int32
	// Echo the exact received body so the test confirms req.Body was restored after verification.
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "echo:%s", string(raw))
	}))
	defer backend.Close()
	r := &Runtime{options: Options{StateDir: t.TempDir()}}
	// Test lazy secret resolution via SetIdleAuthResolver as used after controller restarts.
	SetIdleAuthResolver(&K3s{base: r}, func(name string) (string, error) {
		// Return the pinned webhook signing key for this function.
		if name == "hook-fn" {
			return "whsec-12345", nil
		}
		return "", errors.New("missing")
	})
	app := appRecord{
		Deployment:   model.Deployment{Name: "hook-fn", Status: "running"},
		Spec:         model.Project{Version: 2, Kind: model.FunctionKind, Name: "hook-fn", Route: "api.example.test/hooks/pay", SleepAfter: "1m", Auth: &model.FunctionAuth{Mode: "hmac", Secret: "pay-whsec", Header: "X-Pay-Sig"}},
		OperationID:  "rev-1",
		IdleSleeping: true,
		Upstream:     strings.TrimPrefix(backend.URL, "http://"),
	}
	g := newPublishedTestGateway(t, r, map[string]appRecord{"hook-fn": app})
	// Count wake transitions for this sleeping webhook function.
	g.scale = func(_ context.Context, a appRecord, awake bool) (string, error) {
		// Record only wake attempts.
		if awake {
			wakes.Add(1)
		}
		return a.Upstream, nil
	}
	payload := `{"event":"payment.succeeded"}`
	// Invalid signatures must be rejected with 401 and zero wakes.
	badRec := httptest.NewRecorder()
	badReq := httptest.NewRequest(http.MethodPost, "http://api.example.test/hooks/pay", strings.NewReader(payload))
	badReq.Header.Set("X-Pay-Sig", "sha256="+strings.Repeat("0", 64))
	g.ServeHTTP(badRec, badReq)
	// Reject forged webhook payloads without waking the container.
	if badRec.Code != http.StatusUnauthorized || wakes.Load() != 0 {
		t.Fatalf("bad hmac: code=%d wakes=%d", badRec.Code, wakes.Load())
	}
	// Valid sha256=<hex> signature wakes the function and forwards the intact JSON body.
	mac := hmac.New(sha256.New, []byte("whsec-12345"))
	mac.Write([]byte(payload))
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	goodRec := httptest.NewRecorder()
	goodReq := httptest.NewRequest(http.MethodPost, "http://api.example.test/hooks/pay", strings.NewReader(payload))
	goodReq.Header.Set("X-Pay-Sig", sig)
	g.ServeHTTP(goodRec, goodReq)
	// Authorized webhook must wake once and deliver the complete payload.
	if goodRec.Code != http.StatusOK || wakes.Load() != 1 || goodRec.Body.String() != "echo:"+payload {
		t.Fatalf("good hmac: code=%d wakes=%d body=%q", goodRec.Code, wakes.Load(), goodRec.Body.String())
	}
}

// TestIdleGatewayInvokeFunctionWakesSleepingApp verifies direct controller invocation wakes idle functions.
func TestIdleGatewayInvokeFunctionWakesSleepingApp(t *testing.T) {
	var wakes atomic.Int32
	// Echo method, path and body back to the caller.
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Handled", "yes")
		fmt.Fprintf(w, "%s %s %s", r.Method, r.URL.Path, string(raw))
	}))
	defer backend.Close()
	r := &Runtime{options: Options{StateDir: t.TempDir()}}
	app := appRecord{
		Deployment:   model.Deployment{Name: "invokable", Status: "running"},
		Spec:         model.Project{Version: 2, Kind: model.FunctionKind, Name: "invokable", Route: "api.example.test/fn/echo", SleepAfter: "1m", Auth: &model.FunctionAuth{Mode: "bearer", Secret: "tok"}},
		OperationID:  "rev-1",
		IdleSleeping: true,
		Upstream:     strings.TrimPrefix(backend.URL, "http://"),
	}
	g := newPublishedTestGateway(t, r, map[string]appRecord{"invokable": app})
	r.idle = g
	// Count wake transitions triggered by InvokeFunction.
	g.scale = func(_ context.Context, a appRecord, awake bool) (string, error) {
		// Record only wake operations.
		if awake {
			wakes.Add(1)
		}
		return a.Upstream, nil
	}
	resp, err := r.InvokeFunction(context.Background(), "invokable", model.FunctionInvokeRequest{
		Method: "POST",
		Body:   `{"ping":true}`,
	})
	// Direct invocation must wake the function and return its response without external DNS.
	if err != nil || wakes.Load() != 1 || resp.Status != http.StatusOK || resp.Headers["X-Handled"] != "yes" || resp.Body != `POST /fn/echo {"ping":true}` {
		t.Fatalf("unexpected invoke result: resp=%+v err=%v wakes=%d", resp, err, wakes.Load())
	}
}

// staticIdleBackend serves "<label>:<path>" for route-matching tests.
func staticIdleBackend(t *testing.T, label string) *httptest.Server {
	t.Helper()
	// Return the backend label and observed request path.
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s:%s", label, r.URL.Path)
	}))
}

// newPublishedTestGateway seeds runtime state and populates an in-memory idleGateway without opening a socket.
func newPublishedTestGateway(t *testing.T, r *Runtime, apps map[string]appRecord) *idleGateway {
	t.Helper()
	// Persist the seeded apps so wake/sleep transitions read consistent state.
	if err := r.save(state{Apps: apps}); err != nil {
		t.Fatal(err)
	}
	g := &idleGateway{runtime: r, ctx: context.Background(), routes: map[string][]*idleRoute{}}
	// Populate sorted routes directly without binding 127.0.0.1:7465 in unit tests.
	for _, a := range apps {
		host, entry, err := g.route(a)
		// Every seeded app must have a valid route and sleep duration.
		if err != nil {
			t.Fatal(err)
		}
		g.routes[host] = append(g.routes[host], entry)
	}
	// Sort every host's route table longest-prefix-first just like publish does.
	for host := range g.routes {
		sortIdleRoutes(g.routes[host])
	}
	return g
}
