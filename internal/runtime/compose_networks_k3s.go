package runtime

import (
	"context"
	"hostlier/internal/model"
	"regexp"
)

// sharedDNSAliases rejects names Kubernetes cannot represent without changing Compose discovery.
func sharedDNSAliases(p model.Project) (map[string]string, error) {
	aliases := map[string]string{}
	for _, network := range p.Networks { // Multiple memberships may repeat the same unambiguous peer alias.
		for alias, peer := range network.Peers {
			if len(alias) > 63 || !regexp.MustCompile(`^[a-z]([-a-z0-9]*[a-z0-9])?$`).MatchString(alias) { // Kubernetes Service names have a narrower syntax than Docker aliases.
				return nil, model.Err("NETWORK_DNS", "K3s shared network aliases must be lowercase Service DNS labels starting with a letter")
			}
			if alias == "hostlier-endpoint" || alias == "hostlier-peer" { // Runtime service names cannot be replaced by foreign peer aliases.
				if peer != p.Name {
					return nil, model.Err("NETWORK_DNS", "K3s network aliases hostlier-endpoint and hostlier-peer are reserved; rename the Compose service or alias")
				}
				continue
			}
			aliases[alias] = peer
		}
	}
	return aliases, nil
}

// extendSharedNetworkPolicy grants all ports only between declared peer namespaces.
func (k *K3s) extendSharedNetworkPolicy(p model.Project, policy map[string]any) {
	egress := policy["egress"].([]any)
	// The base Internet rule must not bypass a project consisting entirely of internal bridges.
	if model.InternalNetworks(p) {
		egress = withoutInternetEgress(egress)
	}
	ingress := policy["ingress"].([]any)
	seen := map[string]bool{p.Name: true}
	for _, network := range p.Networks { // DNS aliases do not multiply identical namespace access rules.
		for _, peer := range network.Peers {
			if seen[peer] {
				continue
			}
			seen[peer] = true
			egress = append(egress, map[string]any{"to": []any{k.namespacePeer(peer)}})
			ingress = append(ingress, map[string]any{"from": []any{k.namespacePeer(peer)}})
		}
	}
	policy["egress"], policy["ingress"] = egress, ingress
}

// withoutInternetEgress retains DNS and explicitly authorized namespace grants while removing IP-block routing.
func withoutInternetEgress(rules []any) []any {
	result := []any{}
	for _, rule := range rules { // Generated policies keep each IP-block grant in a separate egress rule.
		entry := rule.(map[string]any)
		internet := false
		for _, target := range entry["to"].([]any) {
			if target.(map[string]any)["ipBlock"] != nil {
				internet = true
			}
		}
		if !internet { // Namespace grants are independent of Internet access.
			result = append(result, rule)
		}
	}
	return result
}

// networkServices publishes stable DNS only after candidate readiness, just like the main application Service.
func (k *K3s) networkServices(p model.Project, version string) ([]map[string]any, error) {
	aliases, err := sharedDNSAliases(p)
	if err != nil { // Unsupported aliases fail before any network object is changed.
		return nil, err
	}
	objects := []map[string]any{}
	if len(p.Networks) == 0 { // A nonparticipating app exposes no shared DNS endpoint.
		return objects, nil
	}
	objects = append(objects, map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": k.metadata(p.Name, "hostlier-peer"), "spec": map[string]any{"clusterIP": "None", "selector": map[string]string{"io.hostlier.version": version}}})
	for alias, peer := range aliases { // Headless peer discovery resolves Pod addresses, preserving all approved network ports.
		objects = append(objects, map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": k.metadata(p.Name, alias), "spec": map[string]any{"type": "ExternalName", "externalName": "hostlier-peer." + k.namespace(peer) + ".svc.cluster.local"}})
	}
	return objects, nil
}

// reconcileNetworkServices switches peer discovery and removes aliases no longer present in the approved topology.
func (k *K3s) reconcileNetworkServices(ctx context.Context, p model.Project, version string, previous model.Project) error {
	objects, err := k.networkServices(p, version)
	if err != nil { // Validation precedes publication and pruning.
		return err
	}
	current := map[string]bool{}
	for _, object := range objects { // Application and ownership labels are checked by the ordinary apply path.
		name := object["metadata"].(map[string]any)["name"].(string)
		current[name] = true
		if err := k.apply(ctx, object); err != nil {
			return err
		}
	}
	old, err := k.networkServices(previous, "")
	if err != nil { // An invalid retained topology must never authorize broad deletion.
		return err
	}
	for _, object := range old { // Only exact names from the previous approved specification are removed.
		name := object["metadata"].(map[string]any)["name"].(string)
		if !current[name] && name != applicationServiceName(p) {
			if err := k.remove(ctx, "service", name, k.namespace(p.Name)); err != nil {
				return err
			}
		}
	}
	return nil
}

// applicationServiceName keeps Compose's common app alias available for peer discovery.
func applicationServiceName(p model.Project) string {
	// Existing applications retain their stable private endpoint name.
	if len(p.Networks) == 0 {
		return "app"
	}
	return "hostlier-endpoint"
}

// preparePrimaryServiceSwitch frees an obsolete endpoint name before it can become a Compose peer alias.
func (k *K3s) preparePrimaryServiceSwitch(ctx context.Context, next, previous model.Project) error {
	// Unchanged primary names retain their stable ClusterIP allocation.
	if previous.Name == "" || applicationServiceName(next) == applicationServiceName(previous) {
		return nil
	}
	// A formerly generated app alias must not be reused as a ClusterIP service with stale fields.
	if len(previous.Networks) > 0 && len(next.Networks) == 0 {
		if err := k.remove(ctx, "service", applicationServiceName(next), k.namespace(next.Name)); err != nil {
			return err
		}
	}
	return k.remove(ctx, "service", applicationServiceName(previous), k.namespace(next.Name))
}
