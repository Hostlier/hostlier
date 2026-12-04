package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"hostlier/internal/config"
	"hostlier/internal/controledge"
	"hostlier/internal/model"
)

// BuildCaddyRoute renders segment-aware routing and optional prefix stripping for one application.
func BuildCaddyRoute(spec model.Project, upstream string) (map[string]any, error) {
	// Transport policy is validated even for callers rendering a route directly.
	if spec.Endpoint != nil {
		// Reject invalid upstream transport before generating a route.
		if err := config.ValidateEndpointTransport(*spec.Endpoint); err != nil {
			return nil, err
		}
	}
	route, e := config.ParseRoute(spec.Route, nil, "")
	// Require a valid canonical route before generating proxy matchers.
	if e != nil {
		return nil, e
	}
	// Policy endpoints own their full route scope, including rejected requests.
	if model.HasTrafficPolicy(spec.Endpoint) {
		return buildTrafficPolicyRoute(spec, upstream, route)
	}
	proxy := endpointProxy(spec, upstream)
	handles := []any{}
	// Strip only a non-root prefix explicitly requested by the project.
	if spec.Proxy != nil && spec.Proxy.StripPrefix && route.Path != "/" {
		handles = append(handles, map[string]any{"handler": "rewrite", "strip_path_prefix": route.Path})
	}
	handles = append(handles, proxy)
	matches := map[string]any{"host": []string{route.Hostname}}
	outer := map[string]any{"host": []string{route.Hostname}}
	routes := []any{}
	// Redirect a bare non-root prefix to its slash form before proxying descendants.
	if route.Path != "/" {
		matches["path"] = []string{route.Path + "/*"}
		outer["path"] = []string{route.Path, route.Path + "/*"}
		// Typed endpoints preserve bare RPC/MCP paths; legacy web prefixes retain slash redirects.
		if model.EndpointPreservesPath(spec) {
			matches["path"] = outer["path"]
		} else {
			routes = append(routes, map[string]any{"match": []any{map[string]any{"host": []string{route.Hostname}, "path": []string{route.Path}}}, "handle": []any{map[string]any{"handler": "static_response", "status_code": 308, "headers": map[string]any{"Location": []string{route.Path + "/"}}}}, "terminal": true})
		}
	}
	routes = append(routes, map[string]any{"match": []any{matches}, "handle": handles, "terminal": true})
	return map[string]any{"@id": "hostlier-app-" + spec.Name, "match": []any{outer}, "handle": []any{map[string]any{"handler": "subroute", "routes": routes}}, "terminal": true}, nil
}

// object obtains or creates a JSON object without discarding sibling configuration.
func object(parent map[string]any, key string) map[string]any {
	result, ok := parent[key].(map[string]any)
	// Replace an absent or differently typed child with a fresh object.
	if !ok {
		result = map[string]any{}
		parent[key] = result
	}
	return result
}

// caddy updates owned routes while preserving unrelated Caddy configuration.
func (r *Runtime) caddy(ctx context.Context, s state) error {
	if err := r.syncIdleRoutes(s); err != nil {
		return err
	}
	// Explicit Nginx selection uses its independently owned standalone edge.
	if usesNginx(r.options.Proxy) {
		err := r.nginx(ctx, s)
		return r.checkIdlePublication(err)
	}
	return r.checkIdlePublication(r.publishCaddy(ctx, s, r.inviteAccessEdgeRoute))
}

// readCaddyConfig fetches and decodes the current Caddy JSON configuration.
func (r *Runtime) readCaddyConfig(ctx context.Context) (map[string]any, error) {
	data, err := request(ctx, r.web, "GET", r.options.CaddyAdmin+"/config/", nil, nil)
	if err != nil {
		return nil, err
	}
	configuration := map[string]any{}
	if string(data) != "null" && json.Unmarshal(data, &configuration) != nil {
		return nil, model.Err("CADDY_CONFIG", "Cannot read Caddy configuration")
	}
	return configuration, nil
}

// ensureHostlierCaddyServer returns or initializes the owned :443 server block after checking conflicts.
func ensureHostlierCaddyServer(configuration map[string]any) (map[string]any, map[string]any, error) {
	servers := object(object(object(configuration, "apps"), "http"), "servers")
	server, ok := servers["hostlier"].(map[string]any)
	if !ok {
		if err := rejectForeignHTTPS(servers); err != nil {
			return nil, nil, err
		}
		server = map[string]any{"listen": []string{":443"}}
		servers["hostlier"] = server
	}
	return servers, server, nil
}

// publishCaddy atomically updates owned routes using the selected direct or gateway application renderer.
func (r *Runtime) publishCaddy(ctx context.Context, s state, build func(appRecord) (map[string]any, error)) error {
	r.edgeMu.Lock()
	defer r.edgeMu.Unlock()
	configuration, e := r.readCaddyConfig(ctx)
	if e != nil {
		return e
	}
	servers, server, e := ensureHostlierCaddyServer(configuration)
	if e != nil {
		return e
	}
	routes := externalRoutes(server)
	// Keep the reserved controller route active when a controller hostname is configured.
	if r.options.Hostname != "" {
		ctrlRoute := controledge.CaddyRoute(r.options.Hostname, r.options.ControllerUpstream, r.options.ControllerUpstream)
		r.gatePrivateHost(r.options.Hostname, ctrlRoute)
		routes = append(routes, ctrlRoute)
	}
	apps := expandedApplications(s)
	directApps := make([]appRecord, 0, len(apps))
	relayedApps := make([]appRecord, 0)
	// Render active application routes in specificity order, isolating relayed apps onto loopback.
	for _, a := range apps {
		if model.Relayed(a.Spec) {
			relayedApps = append(relayedApps, a)
			continue
		}
		directApps = append(directApps, a)
		route, e := build(a)
		// Stop before loading any configuration if one owned route is invalid.
		if e != nil {
			return e
		}
		// Private-domain and internal routes only answer allowed networks.
		r.gatePrivateRoute(a, route)
		routes = append(routes, route)
	}
	// Render master-leased relay hostnames alongside local apps so reloads never clobber leases.
	for _, lease := range r.relayRoutes {
		relayRoute := buildMasterRelayCaddyRoute(lease, r.options.ControllerUpstream)
		r.gatePrivateHost(lease.Hostname, relayRoute)
		routes = append(routes, relayRoute)
	}
	server["routes"] = routes
	server["protocols"] = edgeHTTPVersions(s)
	if len(relayedApps) > 0 {
		relayWorkerRoutes := make([]any, 0, len(relayedApps))
		for _, a := range relayedApps {
			route, e := build(a)
			if e != nil {
				return e
			}
			relayWorkerRoutes = append(relayWorkerRoutes, route)
		}
		servers["hostlier_relay"] = map[string]any{
			"listen":          []string{r.options.RelayLoopback},
			"automatic_https": map[string]any{"disable": true},
			"protocols":       []string{"h1", "h2c"},
			"trusted_proxies": map[string]any{"source": "static", "ranges": []string{"127.0.0.1/32", "::1/128"}},
			"routes":          relayWorkerRoutes,
		}
	} else {
		delete(servers, "hostlier_relay")
	}
	private, e := r.renderPrivateEdge(r.edgeHosts(directApps))
	// Unreadable private certificate material stops publication instead of dropping the domain.
	if e != nil {
		return e
	}
	applyPrivateEdge(configuration, server, private)
	var headers map[string]string
	// Caddy skips unchanged configuration, so rotated certificate files need an explicit reload.
	if len(r.options.PrivateDomains) > 0 && private.fingerprint != r.privateApplied {
		headers = map[string]string{"Cache-Control": "must-revalidate"}
	}
	_, e = request(ctx, r.web, "POST", r.options.CaddyAdmin+"/load", configuration, headers)
	// Remember the loaded material only after Caddy accepted it.
	if e == nil && len(r.options.PrivateDomains) > 0 {
		r.privateApplied = private.fingerprint
	}
	return e
}

// publicReady verifies certificate-valid HTTPS before committing application readiness.
func (r *Runtime) publicReady(ctx context.Context, target string) error {
	return r.publicProbeReady(ctx, target, false)
}

// publicProbeReady requires sustained responses on new connections while the edge and Service converge.
func (r *Runtime) publicProbeReady(ctx context.Context, target string, health bool) error {
	// Explicit local test environments may bypass the external HTTPS gate.
	if target == "" || r.options.SkipPublicHTTPSProbe {
		return nil
	}
	ctx, stop := context.WithTimeout(ctx, r.options.HealthTimeout)
	defer stop()
	client := r.freshProbeClient()
	defer closeProbeClient(client)
	// Private routes are verified through the local edge against the domain's own trust roots.
	privateClient, private, err := r.privateProbeClient(ctx, target, client)
	if err != nil {
		return err
	}
	if private {
		client = privateClient
	}
	if r.probeHTTPTarget(ctx, client, target, "", health) {
		return nil
	}
	// Private routes never depend on public DNS or inbound internet reachability.
	if private {
		return model.Err("HTTPS_NOT_READY", "Private HTTPS not ready; verify the private domain certificate settings and that the edge trusts its root")
	}
	return model.Err("HTTPS_NOT_READY", "HTTPS not ready; verify DNS, certificate validation and external TCP 80/443")
}

func (r *Runtime) freshProbeClient() *http.Client {
	client := *r.web
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	if base, ok := transport.(*http.Transport); ok {
		fresh := base.Clone()
		fresh.DisableKeepAlives = true
		client.Transport = fresh
	}
	return &client
}

func closeProbeClient(client *http.Client) {
	if base, ok := client.Transport.(*http.Transport); ok {
		base.CloseIdleConnections()
	}
}

// probeHTTPTarget requires three consecutive passing responses on fresh connections.
func (r *Runtime) probeHTTPTarget(ctx context.Context, client *http.Client, targetURL, hostOverride string, health bool) bool {
	consecutive := 0
	for ctx.Err() == nil {
		probe, cancel := context.WithTimeout(ctx, 3*time.Second)
		req, err := http.NewRequestWithContext(probe, http.MethodGet, targetURL, nil)
		if err != nil {
			cancel()
			return false
		}
		if hostOverride != "" {
			req.Host = hostOverride
		}
		req.Close = true
		res, doErr := client.Do(req)
		ok := doErr == nil && res.StatusCode < 500
		if ok && health {
			ok = res.StatusCode >= 200 && res.StatusCode < 300
		}
		if doErr == nil {
			res.Body.Close()
		}
		cancel()
		if ok {
			consecutive++
			if consecutive == 3 {
				return true
			}
		} else {
			consecutive = 0
		}
		if pause(ctx, 500*time.Millisecond) != nil {
			break
		}
	}
	return false
}

// rejectForeignHTTPS refuses automatic adoption of an existing HTTPS listener.
func rejectForeignHTTPS(servers map[string]any) error {
	// Inspect all foreign servers before creating a public HTTPS listener.
	for _, other := range servers {
		// Ignore non-object entries that cannot declare a listener.
		if candidate, yes := other.(map[string]any); yes {
			// Inspect the existing server's listener collection when present.
			if listen, yes := candidate["listen"].([]any); yes {
				// Check every address bound by the foreign server.
				for _, p := range listen {
					// A foreign wildcard HTTPS listener conflicts with automatic adoption.
					if p == ":443" || p == "0.0.0.0:443" {
						return model.Err("CADDY_CONFLICT", "Existing HTTPS listener cannot be safely adopted")
					}
				}
			}
		}
	}
	return nil
}

// externalRoutes preserves routes outside the controller-owned application namespace.
func externalRoutes(server map[string]any) []any {
	routes := []any{}
	// Carry forward existing routes when the server already has a route list.
	if existing, ok := server["routes"].([]any); ok {
		// Filter only Hostlier-owned route identifiers.
		for _, route := range existing {
			m, _ := route.(map[string]any)
			id, _ := m["@id"].(string)
			// Preserve unrelated route definitions in their original order.
			if !strings.HasPrefix(id, "hostlier-app-") && !strings.HasPrefix(id, "hostlier-relay-") && id != "hostlier-controller" {
				routes = append(routes, route)
			}
		}
	}
	return routes
}

// validateRouteOwnership rejects overlapping paths already assigned to other applications.
func validateRouteOwnership(s state, proposed model.Project, route model.Route) error {
	// Private workloads do not compete for an empty public route.
	if route.Hostname == "" {
		return nil
	}
	// Compare every named public route while preserving same-app replacement.
	for _, app := range s.Apps {
		// The replacing application already owns its previous declarations.
		if app.Name == proposed.Name {
			continue
		}
		// A secondary listener cannot be claimed through a legacy route.
		for endpoint, project := range model.EndpointProjects(app.Spec) {
			other, err := config.ParseRoute(project.Route, nil, "")
			// Invalid state or overlapping host/path ownership must be inspected before deployment.
			if err != nil || config.ProjectRoutesOverlap(project, other, proposed, route) {
				return model.Err("ROUTE_OWNED", config.RouteConflictMessage(app.Name, endpoint, other, route))
			}
		}
	}
	return nil
}

// runningApplications orders live routes from most to least specific.
func runningApplications(s state) []appRecord {
	apps := []appRecord{}
	// Include only applications that should currently receive traffic.
	for _, a := range s.Apps {
		// Stopped and retained applications must not publish live edge routes.
		if model.Public(a.Spec) && (a.Status == "running" || model.DesiredReplicas(a.Spec) == 0) {
			apps = append(apps, a)
		}
	}
	// Sort longer route prefixes first so a parent route cannot shadow a child.
	sort.Slice(apps, func(i, j int) bool { return len(apps[i].Spec.Route) > len(apps[j].Spec.Route) })
	return apps
}

// applicationEdgeRoute preserves zero-capacity route reservations with an explicit unavailable response.
func applicationEdgeRoute(a appRecord) (map[string]any, error) {
	route, err := BuildCaddyRoute(a.Spec, a.Upstream)
	// Preserve route parsing failures before replacing its response handler.
	if err != nil {
		return nil, err
	}
	// Desired zero has no backend and never wakes on request.
	if model.DesiredReplicas(a.Spec) == 0 {
		route["handle"] = []any{map[string]any{"handler": "static_response", "status_code": 503, "body": "Application scaled to zero"}}
	}
	return route, nil
}
