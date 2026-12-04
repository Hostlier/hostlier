package runtime

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hostlier/internal/model"
)

func fakeCaddyServer(t *testing.T) (*httptest.Server, func() map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var current map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/config/":
			if current == nil {
				_, _ = io.WriteString(w, "null")
				return
			}
			_ = json.NewEncoder(w).Encode(current)
		case "/load":
			var next map[string]any
			if err := json.NewDecoder(r.Body).Decode(&next); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			current = next
			w.WriteHeader(200)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return current
	}
}

func TestWorkerRelayedAppUsesLoopbackCaddyOnly(t *testing.T) {
	caddySrv, loadConfig := fakeCaddyServer(t)
	r, err := newRuntimeBase(Options{
		StateDir:           t.TempDir(),
		CaddyAdmin:         caddySrv.URL,
		Hostname:           "worker.internal.example",
		ControllerUpstream: "127.0.0.1:7463",
		RelayLoopback:      "127.0.0.1:20181",
	})
	if err != nil {
		t.Fatal(err)
	}
	relayedApp := appRecord{
		Deployment: model.Deployment{Name: "shop", URL: "https://shop.apps.example.com", Status: "running"},
		Upstream:   "10.42.0.10:8080",
		Spec: model.Project{
			Version: 1,
			Name:    "shop",
			Route:   "https://shop.apps.example.com",
			Port:    8080,
			Ingress: &model.Ingress{Mode: model.IngressModeRelay},
		},
	}
	directApp := appRecord{
		Deployment: model.Deployment{Name: "local", URL: "https://local.worker.example", Status: "running"},
		Upstream:   "10.42.0.11:8080",
		Spec: model.Project{
			Version: 1,
			Name:    "local",
			Route:   "https://local.worker.example",
			Port:    8080,
		},
	}

	if err := r.caddy(context.Background(), state{Apps: map[string]appRecord{"shop": relayedApp, "local": directApp}}); err != nil {
		t.Fatal(err)
	}
	cfg := loadConfig()
	servers := cfg["apps"].(map[string]any)["http"].(map[string]any)["servers"].(map[string]any)

	// Relayed app must NOT appear on public :443 hostlier server (no ACME on NAT worker).
	publicRoutes := servers["hostlier"].(map[string]any)["routes"].([]any)
	for _, raw := range publicRoutes {
		id, _ := raw.(map[string]any)["@id"].(string)
		if id == "hostlier-app-shop" {
			t.Fatal("relayed app must not be published on public :443 server")
		}
	}

	// Relayed app MUST appear on dedicated loopback hostlier_relay server with automatic_https disabled.
	relayServer, ok := servers["hostlier_relay"].(map[string]any)
	if !ok {
		t.Fatal("expected servers[hostlier_relay] to be configured")
	}
	listen := relayServer["listen"].([]any)
	if len(listen) != 1 || listen[0] != "127.0.0.1:20181" {
		t.Fatalf("unexpected relay loopback listen: %v", listen)
	}
	autoHTTPS := relayServer["automatic_https"].(map[string]any)
	if autoHTTPS["disable"] != true {
		t.Fatalf("expected automatic_https.disable=true, got %v", autoHTTPS)
	}
	relayRoutes := relayServer["routes"].([]any)
	if len(relayRoutes) != 1 || relayRoutes[0].(map[string]any)["@id"] != "hostlier-app-shop" {
		t.Fatalf("expected hostlier-app-shop on loopback server, got %v", relayRoutes)
	}

	// Removing relayed apps cleans up hostlier_relay completely.
	if err := r.caddy(context.Background(), state{Apps: map[string]appRecord{"local": directApp}}); err != nil {
		t.Fatal(err)
	}
	servers = loadConfig()["apps"].(map[string]any)["http"].(map[string]any)["servers"].(map[string]any)
	if _, exists := servers["hostlier_relay"]; exists {
		t.Fatal("expected hostlier_relay to be deleted when no relayed apps remain")
	}
}

func TestWorkerRejectsRelayedAppOnNginxExisting(t *testing.T) {
	r, err := newRuntimeBase(Options{StateDir: t.TempDir(), Proxy: "nginx-existing"})
	if err != nil {
		t.Fatal(err)
	}
	err = r.validateEdgeFeatures(context.Background(), model.Project{
		Name:    "shop",
		Route:   "https://shop.apps.example.com",
		Port:    8080,
		Ingress: &model.Ingress{Mode: model.IngressModeRelay},
	})
	if !hasCode(err, "RELAY_WORKER_EDGE_UNSUPPORTED") {
		t.Fatalf("expected RELAY_WORKER_EDGE_UNSUPPORTED, got %v", err)
	}
}

func TestWorkerLoopbackReadinessProbe(t *testing.T) {
	var hits atomic.Int32
	var gotHost atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost.Store(r.Host)
		hits.Add(1)
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(200)
	}))
	t.Cleanup(srv.Close)

	r, err := newRuntimeBase(Options{
		StateDir:      t.TempDir(),
		RelayLoopback: strings.TrimPrefix(srv.URL, "http://"),
		HealthTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.relayLoopbackProbeReady(context.Background(), "https://shop.apps.example.com/healthz", true); err != nil {
		t.Fatal(err)
	}
	if hits.Load() < 3 || gotHost.Load() != "shop.apps.example.com" {
		t.Fatalf("unexpected probe hits=%d host=%v", hits.Load(), gotHost.Load())
	}
}

func TestMasterSyncRelayIngressAndControlPlanePublisher(t *testing.T) {
	caddySrv, loadConfig := fakeCaddyServer(t)
	pub, err := NewRelayEdgePublisher(Options{
		Proxy:              "caddy",
		StateDir:           t.TempDir(),
		CaddyAdmin:         caddySrv.URL,
		Hostname:           "cp.example.com",
		ControllerUpstream: "127.0.0.1:7463",
	})
	if err != nil {
		t.Fatal(err)
	}
	leases := []model.RelayEdgeRoute{{
		Hostname: "shop.apps.example.com",
		Endpoints: []model.RelayEdgeEndpoint{
			{Path: "/", Protocol: "http"},
			{Path: "/grpc", Protocol: "grpc"},
		},
	}}
	if err := pub.SyncRelayIngress(context.Background(), leases); err != nil {
		t.Fatal(err)
	}
	cfg := loadConfig()
	routes := cfg["apps"].(map[string]any)["http"].(map[string]any)["servers"].(map[string]any)["hostlier"].(map[string]any)["routes"].([]any)
	found := false
	for _, raw := range routes {
		m := raw.(map[string]any)
		if m["@id"] == "hostlier-relay-shop.apps.example.com" {
			found = true
			// Confirm gRPC h2c branch is present inside subroute.
			data, _ := json.Marshal(m)
			if !strings.Contains(string(data), `"application/grpc*"`) || !strings.Contains(string(data), `"h2c"`) {
				t.Fatalf("expected gRPC h2c subroute in master relay route: %s", string(data))
			}
		}
	}
	if !found {
		t.Fatalf("relay route missing from master Caddy config: %v", routes)
	}

	// InspectRelayHost ignores its own hostlier-relay-<host> route, but rejects foreign host collision.
	if err := pub.InspectRelayHost(context.Background(), "shop.apps.example.com"); err != nil {
		t.Fatalf("own relay route should not self-conflict: %v", err)
	}
	if err := pub.InspectRelayHost(context.Background(), "cp.example.com"); !hasCode(err, "ROUTE_OWNED") {
		t.Fatalf("expected controller host conflict, got %v", err)
	}

	// Master relay routes survive subsequent local app publishes on a compute master.
	rt := pub.(*Runtime)
	if err := rt.caddy(context.Background(), state{Apps: map[string]appRecord{
		"local": {
			Deployment: model.Deployment{Name: "local", URL: "https://local.example.com", Status: "running"},
			Upstream:   "10.42.0.12:8080",
			Spec:       model.Project{Version: 1, Name: "local", Route: "https://local.example.com", Port: 8080},
		},
	}}); err != nil {
		t.Fatal(err)
	}
	routes = loadConfig()["apps"].(map[string]any)["http"].(map[string]any)["servers"].(map[string]any)["hostlier"].(map[string]any)["routes"].([]any)
	hasRelay, hasLocal := false, false
	for _, raw := range routes {
		switch raw.(map[string]any)["@id"] {
		case "hostlier-relay-shop.apps.example.com":
			hasRelay = true
		case "hostlier-app-local":
			hasLocal = true
		}
	}
	if !hasRelay || !hasLocal {
		t.Fatalf("expected both relay and local routes to coexist, got hasRelay=%v hasLocal=%v", hasRelay, hasLocal)
	}

	// Verify Nginx route conversion emits explicit grpc_pass + single root catch-all (no spurious /api 308)
	// and uses valid dot-free project names.
	leasesWithSubpath := []model.RelayEdgeRoute{{
		Hostname: "shop.apps.example.com",
		Endpoints: []model.RelayEdgeEndpoint{
			{Path: "/api", Protocol: "http"},
			{Path: "/grpc", Protocol: "grpc"},
		},
	}}
	nginxRoutes := relayNginxRoutes(leasesWithSubpath, "127.0.0.1:7463")
	if len(nginxRoutes) != 2 {
		t.Fatalf("expected 2 nginx routes (grpc + root catch-all), got %d: %+v", len(nginxRoutes), nginxRoutes)
	}
	sawGRPC, sawRootHTTP := false, false
	for _, nr := range nginxRoutes {
		if strings.Contains(nr.Project.Name, ".") {
			t.Fatalf("expected dot-free sanitized project name, got %q", nr.Project.Name)
		}
		if nr.Project.Endpoint != nil && nr.Project.Endpoint.Protocol == "grpc" && nr.Project.Route == "https://shop.apps.example.com/grpc" {
			sawGRPC = true
		}
		if nr.Project.Endpoint == nil && nr.Project.Route == "https://shop.apps.example.com" {
			sawRootHTTP = true
		}
	}
	if !sawGRPC || !sawRootHTTP {
		t.Fatalf("expected grpc and root http catch-all nginx routes, got %+v", nginxRoutes)
	}

	// InspectRelayHost must reject a foreign :443 server even before servers["hostlier"] exists.
	foreignCaddy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"apps":{"http":{"servers":{"foreign":{"listen":[":443"]}}}}}`)
	}))
	defer foreignCaddy.Close()
	foreignPub, err := NewRelayEdgePublisher(Options{
		Proxy:      "caddy",
		StateDir:   t.TempDir(),
		CaddyAdmin: foreignCaddy.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := foreignPub.InspectRelayHost(context.Background(), "shop.apps.example.com"); !hasCode(err, "CADDY_CONFLICT") {
		t.Fatalf("expected CADDY_CONFLICT on foreign :443 listener, got %v", err)
	}
}
