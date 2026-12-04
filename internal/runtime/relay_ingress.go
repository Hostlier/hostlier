package runtime

import (
	"context"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"hostlier/internal/model"
	edge "hostlier/internal/nginx"
)

// NewRelayEdgePublisher constructs an edge-only Caddy or nginx-existing publisher
// for control-plane masters that do not run a local workload runtime.
func NewRelayEdgePublisher(o Options) (model.RelayIngressRuntime, error) {
	if err := validateProxySelection(o.Proxy); err != nil {
		return nil, err
	}
	if err := validatePrivateEdge(o); err != nil {
		return nil, err
	}
	return newRuntimeBase(o)
}

// buildMasterRelayCaddyRoute routes a master-leased hostname to the master controller,
// preserving native h2c framing for gRPC while keeping HTTP/1.1 upgrade & streaming for web/WS/SSE.
func buildMasterRelayCaddyRoute(lease model.RelayEdgeRoute, controllerUpstream string) map[string]any {
	grpcProxy := map[string]any{
		"handler":   "reverse_proxy",
		"upstreams": []any{map[string]any{"dial": controllerUpstream}},
		"transport": map[string]any{"protocol": "http", "versions": []string{"h2c"}},
	}
	httpProxy := map[string]any{
		"handler":        "reverse_proxy",
		"upstreams":      []any{map[string]any{"dial": controllerUpstream}},
		"flush_interval": -1,
	}
	subroutes := []any{
		map[string]any{
			"match":    []any{map[string]any{"header": map[string]any{"Content-Type": []string{"application/grpc*"}}}},
			"handle":   []any{grpcProxy},
			"terminal": true,
		},
		map[string]any{
			"handle":   []any{httpProxy},
			"terminal": true,
		},
	}
	return map[string]any{
		"@id":      "hostlier-relay-" + lease.Hostname,
		"match":    []any{map[string]any{"host": []string{lease.Hostname}}},
		"handle":   []any{map[string]any{"handler": "subroute", "routes": subroutes}},
		"terminal": true,
	}
}

// relayNginxRoutes converts active master relay leases into Nginx shared-include routes
// targeting the master controller. Explicit grpc_pass locations are emitted only for gRPC
// endpoints, paired with a single root HTTP/WS catch-all (unless "/" itself is gRPC) so the
// worker's own BuildCaddyRoute remains authoritative for path matching and slash redirects.
func relayNginxRoutes(leases []model.RelayEdgeRoute, controllerUpstream string) []edge.Route {
	out := make([]edge.Route, 0, len(leases))
	for _, lease := range leases {
		baseName := "relay-" + shortHash(lease.Hostname)
		rootIsGRPC := false
		grpcIdx := 0
		for _, ep := range lease.Endpoints {
			if ep.Protocol != "grpc" && ep.Protocol != "grpcs" {
				continue
			}
			path := ep.Path
			if path == "" {
				path = "/"
			}
			if path == "/" {
				rootIsGRPC = true
			}
			routeURL := "https://" + lease.Hostname
			if path != "/" {
				routeURL += path
			}
			out = append(out, edge.Route{
				Project: model.Project{
					Name:  baseName + "-g" + strconv.Itoa(grpcIdx),
					Route: routeURL,
					Endpoint: &model.Endpoint{
						Exposure: "public",
						Protocol: "grpc",
						Route:    routeURL,
					},
				},
				Upstreams: []string{controllerUpstream},
			})
			grpcIdx++
		}
		if !rootIsGRPC {
			out = append(out, edge.Route{
				Project: model.Project{
					Name:  baseName,
					Route: "https://" + lease.Hostname,
				},
				Upstreams: []string{controllerUpstream},
			})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return len(out[i].Project.Route) > len(out[j].Project.Route) })
	return out
}

// SyncRelayIngress atomically reconciles master-leased hostnames on the owned Caddy or nginx-existing edge.
func (r *Runtime) SyncRelayIngress(ctx context.Context, leases []model.RelayEdgeRoute) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	sorted := append([]model.RelayEdgeRoute(nil), leases...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Hostname < sorted[j].Hostname })

	s, err := r.read()
	if err != nil {
		return err
	}
	r.edgeMu.Lock()
	previous := r.relayRoutes
	r.relayRoutes = sorted
	r.edgeMu.Unlock()

	if err := r.caddy(ctx, s); err != nil {
		r.edgeMu.Lock()
		r.relayRoutes = previous
		r.edgeMu.Unlock()
		return err
	}
	return nil
}

// InspectRelayHost checks whether an external Caddy or Nginx configuration already owns hostname.
func (r *Runtime) InspectRelayHost(ctx context.Context, hostname string) error {
	if hostname == "" {
		return nil
	}
	if usesNginx(r.options.Proxy) {
		_, err := edge.InspectShared(ctx, edge.SharedOptions{}, []string{hostname})
		return err
	}
	r.edgeMu.Lock()
	defer r.edgeMu.Unlock()
	configuration, err := r.readCaddyConfig(ctx)
	if err != nil {
		return err
	}
	servers := object(object(object(configuration, "apps"), "http"), "servers")
	server, _ := servers["hostlier"].(map[string]any)
	if server == nil {
		return rejectForeignHTTPS(servers)
	}
	routes, _ := server["routes"].([]any)
	for _, raw := range routes {
		route, _ := raw.(map[string]any)
		if id, _ := route["@id"].(string); id != "hostlier-relay-"+hostname && tunnelRouteMatchesHost(route, hostname) {
			return model.Err("ROUTE_OWNED", "Relayed hostname is already routed at the master edge")
		}
	}
	return nil
}

// ProbeRelayTLS verifies public certificate readiness on the master for a leased hostname.
func (r *Runtime) ProbeRelayTLS(ctx context.Context, hostname string) error {
	if hostname == "" {
		return nil
	}
	return r.tunnelTLSReady(ctx, "https://"+hostname)
}

// relayLoopbackProbeReady verifies the worker's loopback Caddy listener serves the relayed route
// without requiring public DNS or ACME certificates on a NAT-bound worker.
func (r *Runtime) relayLoopbackProbeReady(ctx context.Context, target string, health bool) error {
	if target == "" || r.options.SkipPublicHTTPSProbe {
		return nil
	}
	parsed, err := url.Parse(target)
	if err != nil || parsed.Hostname() == "" {
		return model.Err("INVALID_ROUTE", "Invalid relayed route target")
	}
	path := parsed.Path
	if path == "" {
		path = "/"
	}
	probeURL := (&url.URL{Scheme: "http", Host: r.options.RelayLoopback, Path: path, RawPath: parsed.RawPath, RawQuery: parsed.RawQuery}).String()
	ctx, stop := context.WithTimeout(ctx, r.options.HealthTimeout)
	defer stop()
	client := r.freshProbeClient()
	defer closeProbeClient(client)
	if r.probeHTTPTarget(ctx, client, probeURL, strings.ToLower(parsed.Hostname()), health) {
		return nil
	}
	return model.Err("RELAY_EDGE_NOT_READY", "Worker loopback relay route not ready")
}

// SyncRelayIngress delegates master relay edge reconciliation to the shared Runtime base.
func (k *K3s) SyncRelayIngress(ctx context.Context, leases []model.RelayEdgeRoute) error {
	return k.base.SyncRelayIngress(ctx, leases)
}

// InspectRelayHost delegates master relay conflict inspection to the shared Runtime base.
func (k *K3s) InspectRelayHost(ctx context.Context, hostname string) error {
	return k.base.InspectRelayHost(ctx, hostname)
}

// ProbeRelayTLS delegates master relay TLS verification to the shared Runtime base.
func (k *K3s) ProbeRelayTLS(ctx context.Context, hostname string) error {
	return k.base.ProbeRelayTLS(ctx, hostname)
}

var _ model.RelayIngressRuntime = (*K3s)(nil)
