package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"hostlier/internal/config"
	"hostlier/internal/model"
)

const (
	relayLeaseActive      = "active"
	relayAuthorizedHeader = "X-Hostlier-Relay-Authorized"
)

// RelayTarget identifies one enrolled worker deployment serving a master-leased hostname.
// v1 constrains len(Targets) == 1; keeping a slice makes multi-worker load balancing additive.
type RelayTarget struct {
	Host        string `json:"host"`
	Fingerprint string `json:"fingerprint"`
	App         string `json:"app"`
}

// RelayLease binds one public hostname on the master to an enrolled worker deployment.
type RelayLease struct {
	Hostname  string                    `json:"hostname"`
	Targets   []RelayTarget             `json:"targets"`
	Endpoints []model.RelayEdgeEndpoint `json:"endpoints,omitempty"`
	Status    string                    `json:"status"`
	CreatedAt int64                     `json:"createdAt"`
	UpdatedAt int64                     `json:"updatedAt"`
}

// RelayLeaseSummary is surfaced in approval reviews and read-only status inspection.
type RelayLeaseSummary struct {
	Hostname    string                    `json:"hostname"`
	Host        string                    `json:"host"`
	App         string                    `json:"app"`
	Endpoints   []model.RelayEdgeEndpoint `json:"endpoints,omitempty"`
	Connections int                       `json:"connections,omitempty"`
}

type relayLeaseSnapshot struct {
	previous map[string]RelayLease
	removed  []string
	added    []string
}

type fleetRelayPreparation struct {
	authorized           bool
	validateResolvedPlan bool
	committedSnap        *relayLeaseSnapshot
	committedChanged     bool
	switchedFromRelayApp string
}

// initializeRelays prepares durable relay lease storage and reconciles active leases on startup.
func (c *Controller) initializeRelays() error {
	if c.state.RelayLeases == nil {
		c.state.RelayLeases = map[string]RelayLease{}
	}
	routes := c.relayEdgeRoutesLocked()
	if len(routes) == 0 {
		return nil
	}
	return c.syncRelayIngressRoutes(context.Background(), routes)
}

func (c *Controller) relayIngressRuntime() model.RelayIngressRuntime {
	if c.opts.RelayIngress != nil {
		return c.opts.RelayIngress
	}
	if pub, ok := c.opts.Runtime.(model.RelayIngressRuntime); ok {
		return pub
	}
	return nil
}

func (c *Controller) relayEdgeRoutesLocked() []model.RelayEdgeRoute {
	out := make([]model.RelayEdgeRoute, 0, len(c.state.RelayLeases))
	for _, lease := range c.state.RelayLeases {
		if lease.Status != relayLeaseActive || len(lease.Targets) == 0 {
			continue
		}
		out = append(out, model.RelayEdgeRoute{
			Hostname:  lease.Hostname,
			Endpoints: append([]model.RelayEdgeEndpoint(nil), lease.Endpoints...),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Hostname < out[j].Hostname })
	return out
}

func (c *Controller) syncRelayIngressRoutes(ctx context.Context, routes []model.RelayEdgeRoute) error {
	pub := c.relayIngressRuntime()
	if pub == nil {
		return nil
	}
	return pub.SyncRelayIngress(ctx, routes)
}

// syncMasterRelayLocked snapshots active relay routes, releases c.mu during edge I/O, and re-acquires c.mu.
func (c *Controller) syncMasterRelayLocked(ctx context.Context, probeAdded []string) error {
	routes := c.relayEdgeRoutesLocked()
	added := append([]string(nil), probeAdded...)
	c.mu.Unlock()
	err := c.syncRelayIngressRoutes(ctx, routes)
	if err == nil && len(added) > 0 {
		err = c.probeRelayHosts(ctx, added)
	}
	c.mu.Lock()
	return err
}

func (c *Controller) inspectRelayHosts(ctx context.Context, leases []RelayLease) error {
	pub := c.relayIngressRuntime()
	if pub == nil {
		return nil
	}
	for _, lease := range leases {
		if err := pub.InspectRelayHost(ctx, lease.Hostname); err != nil {
			return err
		}
	}
	return nil
}

func (c *Controller) probeRelayHosts(ctx context.Context, hostnames []string) error {
	pub := c.relayIngressRuntime()
	if pub == nil {
		return nil
	}
	for _, hostname := range hostnames {
		if err := pub.ProbeRelayTLS(ctx, hostname); err != nil {
			return err
		}
	}
	return nil
}

func leaseOwnedBy(lease RelayLease, hostName, appName string) bool {
	return len(lease.Targets) == 1 && lease.Targets[0].Host == hostName && lease.Targets[0].App == appName
}

// collectRelayEndpoints normalizes a relayed project and groups its public routes by canonical hostname.
func collectRelayEndpoints(spec model.Project, domains []string, reservedHost string) ([]string, map[string][]model.RelayEdgeEndpoint, error) {
	if normalized, err := config.ValidateProject(spec); err == nil {
		spec = normalized
	}
	if !model.Public(spec) {
		return nil, nil, model.Err("INVALID_CONFIG", "ingress.mode relay requires a public route")
	}
	endpoints := model.EndpointProjects(spec)
	if len(endpoints) == 0 {
		return nil, nil, model.Err("INVALID_CONFIG", "ingress.mode relay requires a public route")
	}
	byHost := map[string][]model.RelayEdgeEndpoint{}
	hosts := []string{}
	for _, ep := range endpoints {
		route, err := config.ParseRoute(ep.Route, domains, reservedHost)
		if err != nil {
			return nil, nil, err
		}
		proto := ""
		if ep.Endpoint != nil {
			proto = ep.Endpoint.Protocol
		}
		if _, seen := byHost[route.Hostname]; !seen {
			hosts = append(hosts, route.Hostname)
		}
		byHost[route.Hostname] = append(byHost[route.Hostname], model.RelayEdgeEndpoint{
			Path:     route.Path,
			Protocol: proto,
		})
	}
	sort.Strings(hosts)
	for _, h := range hosts {
		eps := byHost[h]
		sort.Slice(eps, func(i, j int) bool { return eps[i].Path < eps[j].Path })
	}
	return hosts, byHost, nil
}

// validateRelaySpecLocked verifies master domain ownership and hostname uniqueness for a relayed project.
func (c *Controller) validateRelaySpecLocked(hostName string, host HostRecord, spec model.Project) ([]RelayLease, error) {
	if !model.Relayed(spec) {
		return nil, nil
	}
	hosts, byHost, err := collectRelayEndpoints(spec, c.state.Domains, c.state.Hostname)
	if err != nil {
		return nil, err
	}
	now := c.opts.Now().UnixMilli()
	leases := make([]RelayLease, 0, len(hosts))
	for _, hostname := range hosts {
		if err := c.checkMasterRelayHostnameLocked(hostName, spec.Name, hostname); err != nil {
			return nil, err
		}
		created := now
		if prev, ok := c.state.RelayLeases[hostname]; ok && leaseOwnedBy(prev, hostName, spec.Name) && prev.CreatedAt > 0 {
			created = prev.CreatedAt
		}
		leases = append(leases, RelayLease{
			Hostname:  hostname,
			Targets:   []RelayTarget{{Host: hostName, Fingerprint: host.Fingerprint, App: spec.Name}},
			Endpoints: byHost[hostname],
			Status:    relayLeaseActive,
			CreatedAt: created,
			UpdatedAt: now,
		})
	}
	return leases, nil
}

func (c *Controller) checkMasterRelayHostnameLocked(hostName, appName, hostname string) error {
	if c.tunnelHost(hostname) {
		return model.Err("ROUTE_CONFLICT", "Hostname belongs to the tunnel namespace")
	}
	for _, other := range c.reservedProjects() {
		for _, otherEp := range model.EndpointProjects(other) {
			otherRoute, err := config.ParseRoute(otherEp.Route, c.state.Domains, c.state.Hostname)
			if err != nil || otherRoute.Hostname == hostname {
				return model.Err("ROUTE_CONFLICT", "Hostname is already used by a local master application")
			}
		}
	}
	if existing, ok := c.state.RelayLeases[hostname]; ok && existing.Status == relayLeaseActive && !leaseOwnedBy(existing, hostName, appName) {
		return model.Err("ROUTE_CONFLICT", "Hostname is already leased to another workload")
	}
	return nil
}

// checkAndInspectRelaySpecLocked validates master state, inspects external edge conflicts without c.mu, and re-validates.
func (c *Controller) checkAndInspectRelaySpecLocked(ctx context.Context, hostName string, host HostRecord, spec model.Project) ([]RelayLease, error) {
	proposed, err := c.validateRelaySpecLocked(hostName, host, spec)
	if err != nil {
		return nil, err
	}
	c.mu.Unlock()
	inspectErr := c.inspectRelayHosts(ctx, proposed)
	c.mu.Lock()
	if inspectErr != nil {
		return nil, inspectErr
	}
	return c.validateRelaySpecLocked(hostName, host, spec)
}

// prepareFleetRelay validates or commits master relay leases ahead of delegating a worker request.
func (c *Controller) prepareFleetRelay(r *http.Request, id, inner, actor string, host HostRecord, body []byte) (fleetRelayPreparation, error) {
	if r.Method == "POST" && (inner == "/v1/plans" || inner == "/v1/planning") {
		return c.prepareFleetRelayPlan(r.Context(), id, inner, host, body)
	}
	if planID, ok := planApplyID(r.Method, inner); ok {
		return c.prepareFleetRelayApply(r.Context(), id, planID, actor, host)
	}
	return fleetRelayPreparation{}, nil
}

func (c *Controller) prepareFleetRelayPlan(ctx context.Context, id, inner string, host HostRecord, body []byte) (fleetRelayPreparation, error) {
	spec, action, ok := decodePlanRequest(body)
	if !ok {
		return fleetRelayPreparation{}, nil
	}
	if model.Relayed(spec) {
		if _, err := c.checkAndInspectRelaySpecLocked(ctx, id, host, spec); err != nil {
			return fleetRelayPreparation{}, err
		}
		return fleetRelayPreparation{authorized: true}, nil
	}
	if action == "rollback" || action == "scale" {
		return fleetRelayPreparation{authorized: true, validateResolvedPlan: inner == "/v1/plans"}, nil
	}
	return fleetRelayPreparation{}, nil
}

func (c *Controller) prepareFleetRelayApply(ctx context.Context, id, planID, actor string, host HostRecord) (fleetRelayPreparation, error) {
	planRaw, err := c.fleetRequest(ctx, host, "GET", "/v1/plans/"+planID, nil, actor, nil)
	if err != nil {
		return fleetRelayPreparation{}, err
	}
	plan, decoded := decodePlanObject(planRaw)
	if !decoded {
		return fleetRelayPreparation{}, model.Err("HOST_PROTOCOL", "Invalid host deployment plan")
	}
	currentHost, stillEnrolled := c.state.Hosts[id]
	if !stillEnrolled || currentHost.Fingerprint != host.Fingerprint {
		return fleetRelayPreparation{}, model.Err("HOST_REVOKED", "Host enrollment changed")
	}
	if !model.Relayed(plan.Spec) {
		return fleetRelayPreparation{switchedFromRelayApp: plan.Spec.Name}, nil
	}
	proposed, err := c.checkAndInspectRelaySpecLocked(ctx, id, host, plan.Spec)
	if err != nil {
		return fleetRelayPreparation{}, err
	}
	snap, changed := c.commitRelayLeasesLocked(id, plan.Spec.Name, proposed)
	if changed {
		if syncErr := c.syncMasterRelayLocked(ctx, snap.added); syncErr != nil {
			c.restoreRelayLeasesLocked(snap)
			_ = c.syncMasterRelayLocked(ctx, nil)
			return fleetRelayPreparation{}, syncErr
		}
	}
	return fleetRelayPreparation{
		authorized:       true,
		committedSnap:    &snap,
		committedChanged: changed,
	}, nil
}

// finalizeFleetRelay reconciles master relay leases after the worker responds.
func (c *Controller) finalizeFleetRelay(ctx context.Context, id, method, inner string, host HostRecord, body []byte, result any, reqErr error, prep fleetRelayPreparation) error {
	if reqErr != nil {
		if prep.committedSnap != nil && prep.committedChanged {
			c.restoreRelayLeasesLocked(*prep.committedSnap)
			_ = c.syncMasterRelayLocked(ctx, nil)
		}
		return reqErr
	}
	if prep.validateResolvedPlan {
		if plan, decoded := decodePlanObject(result); decoded && model.Relayed(plan.Spec) {
			if _, err := c.checkAndInspectRelaySpecLocked(ctx, id, host, plan.Spec); err != nil {
				return err
			}
		}
	}
	if prep.committedChanged {
		c.state.Generation++
	}
	if prep.switchedFromRelayApp != "" && c.removeRelayLeasesForAppLocked(id, prep.switchedFromRelayApp) {
		c.state.Generation++
		_ = c.syncMasterRelayLocked(ctx, nil)
	}
	if delApp, ok := appDeleteActionTarget(method, inner, body); ok && c.removeRelayLeasesForAppLocked(id, delApp) {
		c.state.Generation++
		_ = c.syncMasterRelayLocked(ctx, nil)
	}
	return nil
}

// commitRelayLeasesLocked atomically replaces all leases owned by (hostName, appName) with proposed.
func (c *Controller) commitRelayLeasesLocked(hostName, appName string, proposed []RelayLease) (relayLeaseSnapshot, bool) {
	if c.state.RelayLeases == nil {
		c.state.RelayLeases = map[string]RelayLease{}
	}
	snap := relayLeaseSnapshot{previous: map[string]RelayLease{}}
	desired := map[string]RelayLease{}
	for _, lease := range proposed {
		desired[lease.Hostname] = lease
	}
	changed := false
	for hostname, existing := range c.state.RelayLeases {
		if !leaseOwnedBy(existing, hostName, appName) {
			continue
		}
		if _, keep := desired[hostname]; !keep {
			snap.previous[hostname] = existing
			snap.removed = append(snap.removed, hostname)
			delete(c.state.RelayLeases, hostname)
			changed = true
		}
	}
	for hostname, lease := range desired {
		if existing, ok := c.state.RelayLeases[hostname]; ok {
			snap.previous[hostname] = existing
		} else {
			snap.added = append(snap.added, hostname)
		}
		c.state.RelayLeases[hostname] = lease
		changed = true
	}
	return snap, changed
}

func (c *Controller) restoreRelayLeasesLocked(snap relayLeaseSnapshot) {
	for _, hostname := range snap.added {
		delete(c.state.RelayLeases, hostname)
	}
	for hostname, lease := range snap.previous {
		c.state.RelayLeases[hostname] = lease
	}
}

func (c *Controller) removeRelayLeasesForAppLocked(hostName, appName string) bool {
	changed := false
	for hostname, lease := range c.state.RelayLeases {
		if leaseOwnedBy(lease, hostName, appName) {
			delete(c.state.RelayLeases, hostname)
			changed = true
		}
	}
	return changed
}

func (c *Controller) removeRelayLeasesForHostLocked(hostName string) bool {
	changed := false
	for hostname, lease := range c.state.RelayLeases {
		for _, target := range lease.Targets {
			if target.Host == hostName {
				delete(c.state.RelayLeases, hostname)
				changed = true
				break
			}
		}
	}
	return changed
}

// relayHostClaimedLocked reports whether an active relay lease currently owns hostname.
func (c *Controller) relayHostClaimedLocked(hostname string) bool {
	lease, ok := c.state.RelayLeases[canonicalHost(hostname)]
	return ok && lease.Status == relayLeaseActive
}

// validateRelayDomainsLocked prevents removing any configured domain that authorizes an active relay lease.
func (c *Controller) validateRelayDomainsLocked(domains []string) error {
	for _, lease := range c.state.RelayLeases {
		if lease.Status != relayLeaseActive {
			continue
		}
		if _, err := config.ParseRoute("https://"+lease.Hostname, domains, c.state.Hostname); err != nil {
			return model.Err("DOMAIN_IN_USE", "Configured domains no longer authorize an active relayed application")
		}
	}
	return nil
}

// relayLeaseSummaries builds approval-review summaries for a relayed deployment plan.
func relayLeaseSummaries(hostName string, spec model.Project) []RelayLeaseSummary {
	if !model.Relayed(spec) {
		return nil
	}
	hosts, byHost, err := collectRelayEndpoints(spec, nil, "")
	if err != nil {
		return nil
	}
	out := make([]RelayLeaseSummary, 0, len(hosts))
	for _, h := range hosts {
		out = append(out, RelayLeaseSummary{Hostname: h, Host: hostName, App: spec.Name, Endpoints: byHost[h]})
	}
	return out
}

func decodePlanRequest(body []byte) (model.Project, string, bool) {
	var req deploymentPlanRequest
	if json.Unmarshal(body, &req) == nil && req.Spec.Name != "" {
		return req.Spec, req.Action, true
	}
	var asyncReq planningRequest
	if json.Unmarshal(body, &asyncReq) == nil && asyncReq.Request.Spec.Name != "" {
		return asyncReq.Request.Spec, asyncReq.Request.Action, true
	}
	return model.Project{}, "", false
}

// apiRelays returns active master-owned relay leases and live worker ingress connection counts.
func (c *Controller) apiRelays(r *http.Request, p []string, _ string) (any, error) {
	if !matches(r, p, "GET", 2, "") {
		return endpointNotFound()
	}
	hosts := make([]string, 0, len(c.state.RelayLeases))
	for h := range c.state.RelayLeases {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	leases := make([]RelayLeaseSummary, 0, len(hosts))
	for _, h := range hosts {
		lease := c.state.RelayLeases[h]
		if lease.Status != relayLeaseActive || len(lease.Targets) == 0 {
			continue
		}
		t := lease.Targets[0]
		conns := 0
		if pool := c.relayPools[t.Fingerprint]; pool != nil {
			conns = pool.count()
		}
		leases = append(leases, RelayLeaseSummary{
			Hostname:    lease.Hostname,
			Host:        t.Host,
			App:         t.App,
			Endpoints:   lease.Endpoints,
			Connections: conns,
		})
	}
	return map[string]any{"relays": leases}, nil
}

func decodePlanObject(result any) (Plan, bool) {
	data, err := json.Marshal(result)
	if err != nil {
		return Plan{}, false
	}
	var plan Plan
	if json.Unmarshal(data, &plan) != nil || plan.ID == "" {
		return Plan{}, false
	}
	return plan, true
}

func appDeleteActionTarget(method, inner string, body []byte) (string, bool) {
	if method != "POST" {
		return "", false
	}
	parts := strings.Split(strings.Trim(inner, "/"), "/")
	if len(parts) != 4 || parts[0] != "v1" || parts[1] != "apps" || parts[3] != "action" {
		return "", false
	}
	var act actionRequest
	if json.Unmarshal(body, &act) != nil || act.Action != "delete" {
		return "", false
	}
	return parts[2], true
}

func planApplyID(method, inner string) (string, bool) {
	if method != "POST" {
		return "", false
	}
	parts := strings.Split(strings.Trim(inner, "/"), "/")
	if len(parts) != 4 || parts[0] != "v1" || parts[1] != "plans" || parts[3] != "apply" {
		return "", false
	}
	return parts[2], true
}
