package controller

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"

	"hostlier/internal/fleet"
	"hostlier/internal/model"
)

type recordingRelayEdge struct {
	mu          sync.Mutex
	synced      [][]model.RelayEdgeRoute
	inspectErr  error
	syncErr     error
	probeErr    error
	inspectHost string
}

func (r *recordingRelayEdge) SyncRelayIngress(_ context.Context, leases []model.RelayEdgeRoute) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.syncErr != nil {
		return r.syncErr
	}
	cp := append([]model.RelayEdgeRoute(nil), leases...)
	r.synced = append(r.synced, cp)
	return nil
}

func (r *recordingRelayEdge) InspectRelayHost(_ context.Context, hostname string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.inspectHost = hostname
	return r.inspectErr
}

func (r *recordingRelayEdge) ProbeRelayTLS(_ context.Context, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.probeErr
}

func (r *recordingRelayEdge) latest() []model.RelayEdgeRoute {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.synced) == 0 {
		return nil
	}
	return r.synced[len(r.synced)-1]
}

// setupRelayPair starts a real master (with fleetMuxListener on TCP + HTTP listener) and
// a NAT-bound worker (outbound-only mTLS to master fleet port) with a loopback backend server.
func setupRelayPair(t *testing.T, workerBackend http.Handler, controlPlane bool) (*humanFixture, *Controller, *recordingRelayEdge, string) {
	t.Helper()
	edge := &recordingRelayEdge{}

	// Start worker's loopback server supporting both HTTP/1.1 (including WS upgrades) and h2c (gRPC).
	loopbackSrv := httptest.NewUnstartedServer(h2c.NewHandler(workerBackend, &http2.Server{}))
	loopbackSrv.Start()
	t.Cleanup(loopbackSrv.Close)
	loopbackAddr := strings.TrimPrefix(loopbackSrv.URL, "http://")

	// Start master controller (either compute or control-plane mode).
	var f *humanFixture
	if controlPlane {
		c, err := NewControlPlane(Options{
			StateDir:     t.TempDir(),
			Hostname:     "master.example.com",
			Config:       model.ServerConfig{Version: 1, Domains: []string{"example.com", "apps.example.com"}},
			Now:          time.Now,
			WriteTimeout: 10 * time.Second,
			RelayIngress: edge,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { closeRelayController(t, c) })
		f = attachHumanFixture(t, c)
	} else {
		c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
		t.Cleanup(func() { closeRelayController(t, c) })
		f = attachHumanFixture(t, c)
		f.c.mu.Lock()
		f.c.opts.RelayIngress = edge
		f.c.state.Domains = []string{"example.com", "apps.example.com"}
		f.c.mu.Unlock()
	}

	if err := f.c.Listen(ListenOptions{TCP: true, Host: "127.0.0.1", Port: 0, FleetAddress: "127.0.0.1:0"}); err != nil {
		t.Fatal(err)
	}

	// Start NAT-bound worker whose local Domains do NOT include apps.example.com.
	workerDir := t.TempDir()
	worker, err := New(Options{
		StateDir:      workerDir,
		Hostname:      "worker.local.lan",
		Config:        model.ServerConfig{Version: 1, Domains: []string{"local.lan"}},
		Runtime:       &recordingRuntime{},
		Now:           time.Now,
		WriteTimeout:  10 * time.Second,
		RelayLoopback: loopbackAddr,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeRelayController(t, worker) })

	workerPin, err := worker.FleetFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	a := f.propose(t, "POST", "/v1/hosts", map[string]string{
		"name":        "mini-pc",
		"url":         "https://unreachable.invalid:7464",
		"fingerprint": workerPin,
	})
	if code, res := approveFixtureRequest(t, f, a); code != 200 {
		t.Fatalf("enroll worker: %d %v", code, res)
	}

	fleetURL := "https://" + f.c.fleetAddress
	masterPin, err := f.c.FleetFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	worker.mu.Lock()
	err = worker.switchMaster(masterPin, fleetURL)
	worker.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	// Wait for BOTH management stream ("h2") and all 4 reverse ingress connections ("hostlier-ingress").
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		f.c.mu.Lock()
		hasMgmt := f.c.fleetSessions[workerPin] != nil && f.c.fleetSessions[workerPin].conn.CanTakeNewRequest()
		f.c.mu.Unlock()
		if hasMgmt && f.c.relayConnections(workerPin) == relayPoolSize {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if got := f.c.relayConnections(workerPin); got != relayPoolSize {
		t.Fatalf("expected %d reverse ingress connections, got %d", relayPoolSize, got)
	}
	return f, worker, edge, "http://" + f.c.Address()
}

func closeRelayController(t *testing.T, c *Controller) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := c.Close(ctx); err != nil {
		t.Error(err)
	}
}

func deployRelayedApp(t *testing.T, f *humanFixture, hostName string, spec map[string]any) (int, map[string]any) {
	t.Helper()
	status, plan := humanHTTP(t, f.c, false, "POST", "/v1/hosts/"+hostName+"/proxy/plans", map[string]any{"spec": spec}, f.token, "")
	if status != 200 {
		return status, plan
	}
	planID := plan["id"].(string)
	fp := plan["fingerprint"].(string)
	approval := f.propose(t, "POST", "/v1/hosts/"+hostName+"/proxy/plans/"+planID+"/apply", map[string]any{
		"approved":    true,
		"fingerprint": fp,
		"requestId":   "req-" + planID,
	})
	return approveFixtureRequest(t, f, approval)
}

func TestRelayEndToEndProtocolsAndFailover(t *testing.T) {
	var cancelObserved atomic.Bool
	var sseReleased = make(chan struct{})
	backend := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/echo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"host":       r.Host,
				"xff":        r.Header.Get("X-Forwarded-For"),
				"xfp":        r.Header.Get("X-Forwarded-Proto"),
				"xfh":        r.Header.Get("X-Forwarded-Host"),
				"spoofed":    r.Header.Get("X-Hostlier-Relay-Upgrade"),
				"method":     r.Method,
				"protoMajor": r.ProtoMajor,
			})
		case "/sse":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			flusher := w.(http.Flusher)
			_, _ = io.WriteString(w, "data: chunk-1\n\n")
			flusher.Flush()
			<-sseReleased
			_, _ = io.WriteString(w, "data: chunk-2\n\n")
			flusher.Flush()
		case "/hang":
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			cancelObserved.Store(true)
		case "/grpc.Test/TrailersOnly":
			// Simulate native gRPC trailers-only error response over h2c.
			w.Header().Set("Content-Type", "application/grpc")
			w.Header().Set("Trailer", "Grpc-Status, Grpc-Message")
			w.WriteHeader(200)
			w.Header().Set("Grpc-Status", "7")
			w.Header().Set("Grpc-Message", "permission-denied")
		case "/grpc.Test/Echo":
			body, _ := io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/grpc")
			w.Header().Set("Trailer", "Grpc-Status")
			w.WriteHeader(200)
			_, _ = w.Write(body)
			w.Header().Set("Grpc-Status", "0")
		case "/ws":
			if r.Header.Get("X-Deny") == "1" {
				w.Header().Set("X-Reason", "nope")
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
				Subprotocols: []string{"chat.v1"},
			})
			if err != nil {
				return
			}
			defer conn.CloseNow()
			for {
				typ, msg, err := conn.Read(r.Context())
				if err != nil {
					return
				}
				if err := conn.Write(r.Context(), typ, append([]byte("echo:"), msg...)); err != nil {
					return
				}
			}
		default:
			http.NotFound(w, r)
		}
	})

	f, worker, edge, masterAddr := setupRelayPair(t, backend, false)

	// 1. Deploy a relayed app through the master approval flow.
	code, res := deployRelayedApp(t, f, "mini-pc", map[string]any{
		"version": 1,
		"name":    "shop",
		"image":   "ghcr.io/example/shop:v1",
		"port":    8080,
		"route":   "shop.apps.example.com",
		"ingress": map[string]any{"mode": "relay"},
	})
	if code != 200 {
		t.Fatalf("deploy relayed app failed: %d %v", code, res)
	}
	if len(edge.latest()) != 1 || edge.latest()[0].Hostname != "shop.apps.example.com" {
		t.Fatalf("expected master edge sync for shop.apps.example.com, got %+v", edge.latest())
	}

	// Verify GET /v1/relays reports the lease and 4 connected ingress streams.
	status, relaysRes := humanHTTP(t, f.c, false, "GET", "/v1/relays", nil, f.token, "")
	if status != 200 {
		t.Fatalf("GET /v1/relays: %d %v", status, relaysRes)
	}
	relays := relaysRes["relays"].([]any)
	if len(relays) != 1 || int(relays[0].(map[string]any)["connections"].(float64)) != relayPoolSize {
		t.Fatalf("unexpected /v1/relays: %+v", relaysRes)
	}

	// 2. HTTP/1.1 request: headers, XFF preservation, spoofed X-Hostlier-Relay-* stripping.
	req, _ := http.NewRequest("GET", masterAddr+"/echo", nil)
	req.Host = "shop.apps.example.com"
	req.Header.Set("X-Forwarded-For", "203.0.113.42")
	req.Header.Set("X-Hostlier-Relay-Upgrade", "websocket") // Spoofed internal header!
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var echo map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&echo)
	resp.Body.Close()
	if resp.StatusCode != 200 || echo["host"] != "shop.apps.example.com" || echo["xff"] != "203.0.113.42" || echo["xfp"] != "https" || echo["spoofed"] != "" {
		t.Fatalf("unexpected echo response (%d): %+v", resp.StatusCode, echo)
	}

	// 3. Relayed hostname must NEVER reach management routes (/v1/status).
	mgmtReq, _ := http.NewRequest("GET", masterAddr+"/v1/status", nil)
	mgmtReq.Host = "shop.apps.example.com"
	mgmtResp, err := http.DefaultClient.Do(mgmtReq)
	if err != nil {
		t.Fatal(err)
	}
	mgmtResp.Body.Close()
	if mgmtResp.StatusCode != 404 {
		t.Fatalf("relayed host reached management route: status %d", mgmtResp.StatusCode)
	}

	// 4. SSE streaming delivers chunk-1 immediately before chunk-2 is written.
	sseReq, _ := http.NewRequest("GET", masterAddr+"/sse", nil)
	sseReq.Host = "shop.apps.example.com"
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(sseResp.Body)
	line1, err := br.ReadString('\n')
	if err != nil || !strings.Contains(line1, "chunk-1") {
		t.Fatalf("expected immediate SSE chunk-1, got %q (%v)", line1, err)
	}
	close(sseReleased)
	rest, _ := io.ReadAll(br)
	sseResp.Body.Close()
	if !strings.Contains(string(rest), "chunk-2") {
		t.Fatalf("expected SSE chunk-2, got %q", string(rest))
	}

	// 5. Client disconnect cancels worker request context.
	hangCtx, hangCancel := context.WithCancel(context.Background())
	hangReq, _ := http.NewRequestWithContext(hangCtx, "GET", masterAddr+"/hang", nil)
	hangReq.Host = "shop.apps.example.com"
	hangResp, err := http.DefaultClient.Do(hangReq)
	if err != nil {
		t.Fatal(err)
	}
	hangCancel()
	hangResp.Body.Close()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !cancelObserved.Load() {
		time.Sleep(20 * time.Millisecond)
	}
	if !cancelObserved.Load() {
		t.Fatal("expected worker request context cancellation when client disconnected")
	}

	// 6. Native gRPC (h2c to master -> reverse H2 -> h2c to worker loopback): trailers & echo survive.
	var h2cMu sync.Mutex
	var h2cConns []net.Conn
	h2cTransport := &http2.Transport{
		AllowHTTP: true,
		DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			if err == nil {
				h2cMu.Lock()
				h2cConns = append(h2cConns, c)
				h2cMu.Unlock()
			}
			return c, err
		},
	}
	t.Cleanup(func() {
		h2cTransport.CloseIdleConnections()
		h2cMu.Lock()
		defer h2cMu.Unlock()
		for _, c := range h2cConns {
			_ = c.Close()
		}
	})
	h2cClient := &http.Client{Transport: h2cTransport}
	grpcReq, _ := http.NewRequest("POST", masterAddr+"/grpc.Test/TrailersOnly", nil)
	grpcReq.Host = "shop.apps.example.com"
	grpcReq.Header.Set("Content-Type", "application/grpc")
	grpcReq.Header.Set("TE", "trailers")
	grpcResp, err := h2cClient.Do(grpcReq)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(grpcResp.Body)
	grpcResp.Body.Close()
	if grpcResp.Trailer.Get("Grpc-Status") != "7" || grpcResp.Trailer.Get("Grpc-Message") != "permission-denied" {
		t.Fatalf("gRPC trailers lost: status=%q message=%q", grpcResp.Trailer.Get("Grpc-Status"), grpcResp.Trailer.Get("Grpc-Message"))
	}

	grpcEchoReq, _ := http.NewRequest("POST", masterAddr+"/grpc.Test/Echo", strings.NewReader("grpc-payload"))
	grpcEchoReq.Host = "shop.apps.example.com"
	grpcEchoReq.Header.Set("Content-Type", "application/grpc")
	grpcEchoReq.Header.Set("TE", "trailers")
	grpcEchoResp, err := h2cClient.Do(grpcEchoReq)
	if err != nil {
		t.Fatal(err)
	}
	grpcBody, _ := io.ReadAll(grpcEchoResp.Body)
	grpcEchoResp.Body.Close()
	if string(grpcBody) != "grpc-payload" || grpcEchoResp.Trailer.Get("Grpc-Status") != "0" {
		t.Fatalf("gRPC echo failed: body=%q trailer=%q", string(grpcBody), grpcEchoResp.Trailer.Get("Grpc-Status"))
	}

	// 7. WebSocket upgrade, bidirectional frames, subprotocol negotiation, and non-101 passthrough.
	wsCtx, wsCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer wsCancel()
	wsURL := "ws://" + strings.TrimPrefix(masterAddr, "http://") + "/ws"
	wsConn, wsResp, err := websocket.Dial(wsCtx, wsURL, &websocket.DialOptions{
		Host:         "shop.apps.example.com",
		Subprotocols: []string{"chat.v1"},
	})
	if err != nil {
		t.Fatalf("websocket dial failed: %v", err)
	}
	if wsConn.Subprotocol() != "chat.v1" || wsResp.StatusCode != 101 {
		t.Fatalf("unexpected ws handshake: subproto=%q status=%d", wsConn.Subprotocol(), wsResp.StatusCode)
	}
	if err := wsConn.Write(wsCtx, websocket.MessageText, []byte("hello-ws")); err != nil {
		t.Fatal(err)
	}
	typ, msg, err := wsConn.Read(wsCtx)
	if err != nil || typ != websocket.MessageText || string(msg) != "echo:hello-ws" {
		t.Fatalf("unexpected ws reply: typ=%v msg=%q err=%v", typ, string(msg), err)
	}
	_ = wsConn.Close(websocket.StatusNormalClosure, "done")

	// Non-101 rejection must return exact status and header.
	_, denyResp, denyErr := websocket.Dial(wsCtx, wsURL, &websocket.DialOptions{
		Host:       "shop.apps.example.com",
		HTTPHeader: http.Header{"X-Deny": []string{"1"}},
	})
	if denyResp != nil && denyResp.Body != nil {
		denyResp.Body.Close()
	}
	if denyErr == nil || denyResp == nil || denyResp.StatusCode != 403 || denyResp.Header.Get("X-Reason") != "nope" {
		t.Fatalf("expected 403 WS rejection passthrough, got resp=%+v err=%v", denyResp, denyErr)
	}

	// 8. Pool failover: drop one reverse connection and verify traffic keeps flowing and slot reconnects.
	workerPin, _ := worker.FleetFingerprint()
	pool := f.c.relayPoolFor(workerPin)
	pool.mu.Lock()
	dropped := pool.conns[0]
	pool.mu.Unlock()
	_ = dropped.raw.Close()
	for i := 0; i < 8; i++ {
		r2, _ := http.NewRequest("GET", masterAddr+"/echo", nil)
		r2.Host = "shop.apps.example.com"
		resp2, err := http.DefaultClient.Do(r2)
		if err != nil || resp2.StatusCode != 200 {
			t.Fatalf("request %d after pool drop failed: resp=%v err=%v", i, resp2, err)
		}
		resp2.Body.Close()
	}

	// 9. Unenrolled cert on fleet port must be rejected (TLS 1.3 delivers server alert on first Read).
	rogueID, _ := fleet.Generate()
	roguePin, _ := fleet.Fingerprint(rogueID.Certificate)
	masterPin, _ := f.c.FleetFingerprint()
	rogueCfg, _ := fleet.IngressClientTLS(rogueID, masterPin)
	rawConn, err := net.DialTimeout("tcp", f.c.fleetAddress, 2*time.Second)
	if err == nil {
		tlsConn := tls.Client(rawConn, rogueCfg)
		_ = tlsConn.SetDeadline(time.Now().Add(2 * time.Second))
		err = tlsConn.Handshake()
		if err == nil {
			var b [1]byte
			_, err = tlsConn.Read(b[:])
		}
		tlsConn.Close()
		if err == nil {
			t.Fatal("expected unenrolled peer handshake/read to fail")
		}
	}
	if f.c.relayConnections(roguePin) != 0 {
		t.Fatal("unenrolled peer registered in relay pool")
	}
}

func TestRelayLeaseLifecycleSecurityAndControlPlane(t *testing.T) {
	backend := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok:"+r.Host)
	})
	// Test on a control-plane-only master wired with RelayIngress!
	f, worker, edge, masterAddr := setupRelayPair(t, backend, true)

	// 1. Direct local plan on worker with ingress.mode=relay must fail without master delegation.
	workerStatus, workerErr := humanHTTP(t, worker, true, "POST", "/v1/plans", map[string]any{
		"spec": map[string]any{
			"version": 1,
			"name":    "rogue",
			"image":   "ghcr.io/example/rogue:v1",
			"port":    8080,
			"route":   "rogue.apps.example.com",
			"ingress": map[string]any{"mode": "relay"},
		},
	}, "", "")
	if workerStatus == 200 || workerErr["error"].(map[string]any)["code"] != "RELAY_REQUIRES_MASTER" {
		t.Fatalf("expected RELAY_REQUIRES_MASTER on direct worker plan, got %d %v", workerStatus, workerErr)
	}

	// 2. Master rejects unauthorized domain during plan.
	unauthStatus, _ := humanHTTP(t, f.c, false, "POST", "/v1/hosts/mini-pc/proxy/plans", map[string]any{
		"spec": map[string]any{
			"version": 1,
			"name":    "bad",
			"image":   "ghcr.io/example/bad:v1",
			"port":    8080,
			"route":   "bad.other.org",
			"ingress": map[string]any{"mode": "relay"},
		},
	}, f.token, "")
	if unauthStatus == 200 {
		t.Fatal("expected master to reject unauthorized domain for relayed app")
	}

	// 3. Plan + review displays relayLeases, then apply commits lease on control-plane master.
	status, plan := humanHTTP(t, f.c, false, "POST", "/v1/hosts/mini-pc/proxy/plans", map[string]any{
		"spec": map[string]any{
			"version": 1,
			"name":    "shop",
			"image":   "ghcr.io/example/shop:v1",
			"port":    8080,
			"route":   "shop.apps.example.com",
			"ingress": map[string]any{"mode": "relay"},
		},
	}, f.token, "")
	if status != 200 {
		t.Fatalf("plan failed: %d %v", status, plan)
	}
	approval := f.propose(t, "POST", "/v1/hosts/mini-pc/proxy/plans/"+plan["id"].(string)+"/apply", map[string]any{
		"approved":    true,
		"fingerprint": plan["fingerprint"].(string),
		"requestId":   "req-cp-apply",
	})
	// Review must surface relayLeases to the human approver.
	review := approval["review"].(map[string]any)
	if leases, ok := review["relayLeases"].([]any); !ok || len(leases) != 1 {
		t.Fatalf("expected relayLeases in human approval review, got %+v", review)
	}
	if code, res := approveFixtureRequest(t, f, approval); code != 200 {
		t.Fatalf("apply failed: %d %v", code, res)
	}

	// Traffic works through the control-plane master immediately.
	req, _ := http.NewRequest("GET", masterAddr+"/shop-route", nil)
	req.Host = "shop.apps.example.com"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "ok:shop.apps.example.com" {
		t.Fatalf("expected control-plane relay traffic, got %d %q", resp.StatusCode, string(body))
	}

	// 4. Second app trying to claim the same hostname is rejected with ROUTE_CONFLICT.
	conflictStatus, conflictRes := humanHTTP(t, f.c, false, "POST", "/v1/hosts/mini-pc/proxy/plans", map[string]any{
		"spec": map[string]any{
			"version": 1,
			"name":    "other",
			"image":   "ghcr.io/example/other:v1",
			"port":    8080,
			"route":   "shop.apps.example.com",
			"ingress": map[string]any{"mode": "relay"},
		},
	}, f.token, "")
	if conflictStatus == 200 || conflictRes["error"].(map[string]any)["code"] != "ROUTE_CONFLICT" {
		t.Fatalf("expected ROUTE_CONFLICT for duplicate leased host, got %d %v", conflictStatus, conflictRes)
	}

	// 5. Master refuses removing the domain that authorizes an active relay lease.
	f.c.mu.Lock()
	domErr := f.c.validateDomains([]string{"other.org"})
	f.c.mu.Unlock()
	if domErr == nil || domErr.(*model.Error).Code != "DOMAIN_IN_USE" {
		t.Fatalf("expected DOMAIN_IN_USE when removing leased domain, got %v", domErr)
	}

	// 6. Worker restart (validateDomains) succeeds even though shop's domain is not in worker's local Domains.
	worker.mu.Lock()
	workerDomErr := worker.validateDomains([]string{"local.lan"})
	worker.mu.Unlock()
	if workerDomErr != nil {
		t.Fatalf("worker validateDomains should allow master-authorized relayed app, got %v", workerDomErr)
	}

	// 7. Revoking the worker immediately closes ingress pool, removes lease, syncs edge, and stops traffic.
	revokeApproval := f.propose(t, "DELETE", "/v1/hosts/mini-pc", nil)
	if code, res := approveFixtureRequest(t, f, revokeApproval); code != 200 {
		t.Fatalf("revoke host failed: %d %v", code, res)
	}
	if len(edge.latest()) != 0 {
		t.Fatalf("expected empty relay edge routes after host revoke, got %+v", edge.latest())
	}
	workerPin, _ := worker.FleetFingerprint()
	if f.c.relayConnections(workerPin) != 0 {
		t.Fatalf("expected 0 ingress connections after host revoke")
	}
	f.c.mu.Lock()
	_, stillLeased := f.c.state.RelayLeases["shop.apps.example.com"]
	f.c.mu.Unlock()
	if stillLeased {
		t.Fatal("expected relay lease to be deleted on host revoke")
	}
	req2, _ := http.NewRequest("GET", masterAddr+"/shop-route", nil)
	req2.Host = "shop.apps.example.com"
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode == 200 || strings.Contains(string(body2), "ok:shop.apps.example.com") {
		t.Fatalf("expected rejected request after host revoke, got %d %q", resp2.StatusCode, string(body2))
	}
}

func TestRelayReviewRegressionFixes(t *testing.T) {
	var stuckWSClosed atomic.Bool
	backend := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/__hostlier_access/") {
			w.WriteHeader(200)
			_, _ = io.WriteString(w, "worker-access:"+r.URL.Path)
			return
		}
		if r.URL.Path == "/ws-stuck" {
			// Hijack raw TCP and ignore client EOF/half-close until worker closes upConn.
			rc := http.NewResponseController(w)
			conn, brw, err := rc.Hijack()
			if err != nil {
				return
			}
			defer func() {
				conn.Close()
				stuckWSClosed.Store(true)
			}()
			_, _ = brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: s3pPLMBiTxaQ9kYGzzhZRbK+xOo=\r\n\r\n")
			_ = brw.Flush()
			// Block until worker forcibly closes upConn via drain timer cancellation!
			buf := make([]byte, 64)
			for {
				if _, err := conn.Read(buf); err != nil {
					// Ignore clean EOF once? No: on TCP CloseWrite conn.Read returns io.EOF immediately,
					// so block on a second channel / sleep until write fails to simulate ignoring CloseWrite!
					break
				}
			}
			for {
				time.Sleep(30 * time.Millisecond)
				if _, err := conn.Write([]byte{0x89, 0x00}); err != nil {
					return
				}
			}
		}
		_, _ = io.WriteString(w, "ok")
	})

	f, worker, edge, masterAddr := setupRelayPair(t, backend, false)

	// 1. Deploy relayed app v1 so we have a committed revision on the worker.
	code, res := deployRelayedApp(t, f, "mini-pc", map[string]any{
		"version": 1,
		"name":    "shop",
		"image":   "ghcr.io/example/shop:v1",
		"port":    8080,
		"route":   "shop.apps.example.com",
		"ingress": map[string]any{"mode": "relay"},
	})
	if code != 200 {
		t.Fatalf("initial deploy failed: %d %v", code, res)
	}
	// Wait for worker async operation to complete so shop exists with revision history.
	deadline := time.Now().Add(5 * time.Second)
	var firstRevID string
	for time.Now().Before(deadline) {
		worker.mu.Lock()
		app := worker.state.Applications["shop"]
		if app != nil && app.Status == "running" && len(app.Revisions) > 0 {
			firstRevID = app.Revisions[0].ID
		}
		worker.mu.Unlock()
		if firstRevID != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if firstRevID == "" {
		t.Fatal("worker deployment did not finish")
	}

	// 2. Finding 1: /__hostlier_access/* on relayed host reaches the worker, not master serveAppAccess.
	accReq, _ := http.NewRequest("GET", masterAddr+"/__hostlier_access/login", nil)
	accReq.Host = "shop.apps.example.com"
	accResp, err := http.DefaultClient.Do(accReq)
	if err != nil {
		t.Fatal(err)
	}
	accBody, _ := io.ReadAll(accResp.Body)
	accResp.Body.Close()
	if accResp.StatusCode != 200 || string(accBody) != "worker-access:/__hostlier_access/login" {
		t.Fatalf("expected /__hostlier_access/* to relay to worker, got %d %q", accResp.StatusCode, string(accBody))
	}

	// 3. Finding 2: scale (deployed spec + resources) AND rollback (minimal spec without ingress) succeed on relayed app.
	worker.mu.Lock()
	scaledSpec := worker.state.Applications["shop"].Spec
	worker.mu.Unlock()
	scaledSpec.Resources = &model.Limits{CPU: "0.5", Memory: "256Mi"}
	scaleStatus, scalePlan := humanHTTP(t, f.c, false, "POST", "/v1/hosts/mini-pc/proxy/plans", map[string]any{
		"action": "scale",
		"spec":   scaledSpec,
	}, f.token, "")
	if scaleStatus != 200 {
		t.Fatalf("expected scale plan on relayed app to succeed, got %d %v", scaleStatus, scalePlan)
	}

	rbStatus, rbPlan := humanHTTP(t, f.c, false, "POST", "/v1/hosts/mini-pc/proxy/plans", map[string]any{
		"action":   "rollback",
		"revision": firstRevID,
		"spec": map[string]any{
			"version": 1,
			"name":    "shop",
			"image":   "ghcr.io/example/shop:v1",
			"port":    8080,
			"route":   "shop.apps.example.com",
		},
	}, f.token, "")
	if rbStatus != 200 {
		t.Fatalf("expected rollback plan on relayed app to succeed, got %d %v", rbStatus, rbPlan)
	}

	// 4. Finding 3: v2 kind: function shorthand (no explicit endpoint) plans & applies with ingress.mode=relay.
	fnCode, fnRes := deployRelayedApp(t, f, "mini-pc", map[string]any{
		"version": 2,
		"kind":    "function",
		"name":    "hello-fn",
		"source":  map[string]any{"image": "ghcr.io/example/fn:v1"},
		"port":    8080,
		"route":   "fn.apps.example.com",
		"ingress": map[string]any{"mode": "relay"},
	})
	if fnCode != 200 {
		t.Fatalf("expected v2 function relay deploy to succeed, got %d %v", fnCode, fnRes)
	}

	// 5. Finding 4: ProbeRelayTLS failure rolls back the newly added lease and edge routes cleanly.
	edge.mu.Lock()
	edge.probeErr = model.Err("HTTPS_NOT_READY", "TLS cert failed")
	edge.mu.Unlock()
	failCode, _ := deployRelayedApp(t, f, "mini-pc", map[string]any{
		"version": 1,
		"name":    "broken-tls",
		"image":   "ghcr.io/example/broken:v1",
		"port":    8080,
		"route":   "broken.apps.example.com",
		"ingress": map[string]any{"mode": "relay"},
	})
	edge.mu.Lock()
	edge.probeErr = nil
	edge.mu.Unlock()
	if failCode == 200 {
		t.Fatal("expected ProbeRelayTLS failure to abort apply")
	}
	f.c.mu.Lock()
	_, brokenExists := f.c.state.RelayLeases["broken.apps.example.com"]
	f.c.mu.Unlock()
	if brokenExists {
		t.Fatal("expected failed ProbeRelayTLS lease to be rolled back")
	}

	// 6. Finding 7: Half-close-ignoring WebSocket backend is cleaned up by bounded drain timer.
	origDrain := relayWSDrainTimeoutNs.Swap(int64(150 * time.Millisecond))
	defer relayWSDrainTimeoutNs.Store(origDrain)

	rawWS, err := net.DialTimeout("tcp", strings.TrimPrefix(masterAddr, "http://"), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(rawWS, "GET /ws-stuck HTTP/1.1\r\nHost: shop.apps.example.com\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n")
	wsReader := bufio.NewReader(rawWS)
	wsUpResp, err := http.ReadResponse(wsReader, &http.Request{Method: "GET"})
	if err != nil || wsUpResp.StatusCode != 101 {
		rawWS.Close()
		t.Fatalf("expected 101 on /ws-stuck, got resp=%v err=%v", wsUpResp, err)
	}
	// Disconnect client cleanly (EOF) while backend ignores TCP CloseWrite.
	rawWS.Close()
	drainDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(drainDeadline) && !stuckWSClosed.Load() {
		time.Sleep(25 * time.Millisecond)
	}
	if !stuckWSClosed.Load() {
		t.Fatal("expected half-close-ignoring WS backend to be cleaned up by drain timer")
	}

	// 7. Finding 9: validateTunnelNamespace detects overlap with active RelayLeases,
	// and read-only action grant can read GET /v1/relays.
	f.c.mu.Lock()
	f.c.opts.TunnelDomain = "apps.example.com"
	tunErr := f.c.validateTunnelNamespace()
	f.c.opts.TunnelDomain = ""
	roCreds := f.c.credentials("ro-monitor")
	f.c.state.Authorizations["ro-grant"] = &Authorization{
		ID:            "ro-grant",
		Device:        roCreds["clientId"].(string),
		Host:          "local",
		Scope:         "actions",
		Actions:       []string{model.AppsRead},
		NoExpiry:      true,
		UnlimitedUses: true,
	}
	f.c.mu.Unlock()
	if tunErr == nil || tunErr.(*model.Error).Code != "ROUTE_CONFLICT" {
		t.Fatalf("expected validateTunnelNamespace conflict with active relay lease, got %v", tunErr)
	}
	roStatus, _ := humanHTTP(t, f.c, false, "GET", "/v1/relays", nil, roCreds["token"].(string), "")
	if roStatus != 200 {
		t.Fatalf("expected read-only grant to access GET /v1/relays, got %d", roStatus)
	}

	// 8. App delete action removes that app's relay lease while leaving other leases intact.
	// Wait for hello-fn operation to finish so it is not busy before deleting.
	for time.Now().Before(time.Now().Add(5 * time.Second)) {
		worker.mu.Lock()
		fnApp := worker.state.Applications["hello-fn"]
		busy := worker.busy("hello-fn")
		worker.mu.Unlock()
		if fnApp != nil && !busy {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	delApproval := f.propose(t, "POST", "/v1/hosts/mini-pc/proxy/apps/hello-fn/action", map[string]any{"action": "delete"})
	if delCode, delRes := approveFixtureRequest(t, f, delApproval); delCode != 200 {
		t.Fatalf("delete relayed app failed: %d %v", delCode, delRes)
	}
	f.c.mu.Lock()
	_, fnStillLeased := f.c.state.RelayLeases["fn.apps.example.com"]
	_, shopStillLeased := f.c.state.RelayLeases["shop.apps.example.com"]
	f.c.mu.Unlock()
	if fnStillLeased || !shopStillLeased {
		t.Fatalf("expected fn lease removed and shop lease kept, got fn=%v shop=%v", fnStillLeased, shopStillLeased)
	}
}
