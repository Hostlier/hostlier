package runtime

import (
	"context"

	"hostlier/internal/model"
	edge "hostlier/internal/nginx"
)

// usesNginx reports whether routes are published into the operator's existing Nginx.
func usesNginx(proxy string) bool {
	return proxy == "nginx-existing"
}

// nginx publishes the desired applications as an isolated include in the operator's existing Nginx.
func (r *Runtime) nginx(ctx context.Context, s state) error {
	routes := []edge.Route{}
	// Runtime service endpoints retain balancing responsibility on Kubernetes.
	for _, app := range expandedApplications(s) {
		if model.Relayed(app.Spec) {
			continue
		}
		routes = append(routes, edge.Route{Project: app.Spec, Upstreams: []string{app.Upstream}, Unavailable: model.DesiredReplicas(app.Spec) == 0})
	}
	r.edgeMu.Lock()
	relays := append([]model.RelayEdgeRoute(nil), r.relayRoutes...)
	r.edgeMu.Unlock()
	routes = append(routes, relayNginxRoutes(relays, r.options.ControllerUpstream)...)
	return edge.ApplyShared(ctx, edge.SharedOptions{}, r.options.Hostname, r.options.ControllerUpstream, routes)
}

// validateProxySelection rejects accidental fallback from an unsupported proxy name.
func validateProxySelection(proxy string) error {
	// Empty selection retains the original Caddy default.
	switch proxy {
	case "", "caddy", "nginx-existing":
		return nil
	// Removed modes are named explicitly so old installations get an actionable error, not a silent Caddy fallback.
	case "nginx", "nginx-gateway":
		return model.Err("PROXY", "The "+proxy+" proxy mode was removed; reinstall with --proxy nginx-existing or caddy")
	default:
		return model.Err("PROXY", "Supported proxies are caddy and nginx-existing")
	}
}

// validateRuntimeOptions centralizes recovery fencing and selected proxy validation.
func validateRuntimeOptions(o Options) error {
	// Restored metadata must use its original operational ownership path.
	if err := model.ValidateRecoveryLocation(o.StateDir); err != nil {
		return err
	}
	if err := validateProxySelection(o.Proxy); err != nil {
		return err
	}
	return validatePrivateEdge(o)
}

// inspectExternalRoute refuses occupied external hostnames before creating any Docker workload.
func (r *Runtime) inspectExternalRoute(ctx context.Context, route model.Route) error {
	// Private workloads and standalone edges do not reserve names in an external Nginx configuration.
	if r.options.Proxy != "nginx-existing" || route.Hostname == "" {
		return nil
	}
	_, err := edge.InspectShared(ctx, edge.SharedOptions{}, []string{route.Hostname})
	return err
}

// validateOwnedRoute checks both Hostlier applications and external hostname ownership before mutation.
func (r *Runtime) validateOwnedRoute(ctx context.Context, s state, proposed model.Project, route model.Route) error {
	// Internal overlap remains an error independently of whether an external edge is selected.
	if err := validateRouteOwnership(s, proposed, route); err != nil {
		return err
	}
	return r.inspectExternalRoute(ctx, route)
}
