package runtime

import (
	"context"
	"hostlier/internal/model"
	"net/url"
)

// sharedNetworkName scopes Compose bridges independently of application-owned networks.
func (r *Runtime) sharedNetworkName(key string) string {
	return "hostlier-shared-" + r.owner + "-" + key
}

// ensureSharedNetwork never adopts a bridge created by another server or application.
func (r *Runtime) ensureSharedNetwork(ctx context.Context, key string, internal bool) (string, error) {
	name := r.sharedNetworkName(key)
	labels := r.labels("")
	labels["io.hostlier.network"] = key
	return r.ensureBridge(ctx, name, labels, internal)
}

// ensureBridge verifies immutable network isolation before permitting a workload attachment.
func (r *Runtime) ensureBridge(ctx context.Context, name string, labels map[string]string, internal bool) (string, error) {
	var network struct {
		Labels   map[string]string
		Driver   string
		Internal bool
	}
	err := r.api(ctx, "GET", "/networks/"+url.PathEscape(name), nil, &network, nil)
	// Only an authoritative absence permits creation; permission and transport failures remain errors.
	if hasCode(err, "HTTP_404") {
		err = r.api(ctx, "POST", "/networks/create", map[string]any{"Name": name, "Driver": "bridge", "Internal": internal, "Labels": labels}, nil, nil)
		return name, err
	}
	// A failed inspection cannot establish ownership or policy.
	if err != nil {
		return "", err
	}
	// All ownership dimensions must match, including the distinct shared-network resource label.
	for key, value := range labels {
		if network.Labels[key] != value { // Matching a network name alone does not authorize its use.
			return "", model.Err("OWNERSHIP", "Network belongs to another owner or resource")
		}
	}
	// Docker cannot update internal isolation in place without disrupting every attached application.
	if network.Internal != internal || network.Driver != "bridge" {
		return "", model.Err("NETWORK_POLICY", "Existing network has a different driver or internal policy; choose a new network name")
	}
	return name, nil
}

// groupNetworks attaches the candidate without publishing its stable aliases before readiness.
func (d *dockerDeployment) groupNetworks(endpoints map[string]any) error {
	for key, network := range d.spec.Networks { // Each declared bridge is independently verified before container creation.
		name, err := d.runtime.ensureSharedNetwork(d.ctx, key, network.Internal)
		if err != nil {
			return err
		}
		endpoints[name] = map[string]any{}
	}
	return nil
}

// sharedAliases removes the old namespace's discovery before publishing the ready candidate.
func (d *dockerDeployment) sharedAliases() error {
	// Old memberships may include networks removed by this update.
	if d.old.Anchor != "" && d.old.Anchor != d.anchor {
		if err := d.runtime.detachSharedNetworks(d.ctx, d.old.Spec, d.old.Anchor); err != nil {
			return err
		}
	}
	return d.runtime.publishSharedAliases(d.ctx, d.spec, d.anchor)
}

// detachSharedNetworks operates only on the inspected owner namespace and its recorded memberships.
func (r *Runtime) detachSharedNetworks(ctx context.Context, p model.Project, anchor string) error {
	// No shared topology requires no additional Docker lookups.
	if len(p.Networks) == 0 {
		return nil
	}
	// A retained container ID must still belong to this application before network mutation.
	if _, err := r.container(ctx, anchor, p.Name); err != nil {
		return err
	}
	for key := range p.Networks { // Never detach unrelated networks discovered through daemon inspection.
		if err := r.disconnectGroupNetwork(ctx, anchor, r.sharedNetworkName(key)); err != nil {
			return err
		}
	}
	return nil
}

// publishSharedAliases is shared by candidate activation and restoration of the previous revision.
func (r *Runtime) publishSharedAliases(ctx context.Context, p model.Project, anchor string) error {
	// An application without shared networks needs no namespace or bridge mutation.
	if len(p.Networks) == 0 {
		return nil
	}
	// Ownership is rechecked before changing DNS names or connectivity.
	if _, err := r.container(ctx, anchor, p.Name); err != nil {
		return err
	}
	for key, network := range p.Networks { // Alias publication cannot weaken the reviewed internal-network policy.
		name, err := r.ensureSharedNetwork(ctx, key, network.Internal)
		if err != nil {
			return err
		}
		if err := r.disconnectGroupNetwork(ctx, anchor, name); err != nil { // Reconnect is Docker's supported way to replace the endpoint alias set.
			return err
		}
		if err := r.api(ctx, "POST", "/networks/"+url.PathEscape(name)+"/connect", map[string]any{"Container": anchor, "EndpointConfig": map[string]any{"Aliases": network.Aliases}}, nil, nil); err != nil {
			return err
		}
	}
	return nil
}

// ensureApplicationNetwork keeps the infrastructure bridge from bypassing internal-only shared networks.
func (r *Runtime) ensureApplicationNetwork(ctx context.Context, p model.Project) (string, error) {
	// Legacy application networks preserve their existing inspection contract.
	if len(p.Networks) == 0 {
		return r.ensureNetwork(ctx, p.Name)
	}
	return r.ensureBridge(ctx, r.applicationNetwork(p.Name), r.labels(p.Name), model.InternalNetworks(p))
}

// activateAliases changes discovery only after the candidate has passed readiness.
func (d *dockerDeployment) activateAliases() error {
	// Private endpoint consumers and shared-network peers have distinct DNS scopes.
	if err := d.privateAlias(); err != nil {
		return err
	}
	return d.sharedAliases()
}

// sharedHealthDiscovery withdraws network reachability when a required group member is unhealthy.
func (r *Runtime) sharedHealthDiscovery(ctx context.Context, app appRecord, status string) error {
	// Recovery restores only the membership recorded for the active revision.
	if status == "running" {
		return r.publishSharedAliases(ctx, app.Spec, app.Anchor)
	}
	return r.detachSharedNetworks(ctx, app.Spec, app.Anchor)
}
