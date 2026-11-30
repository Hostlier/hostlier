package cli

import (
	"fmt"
	"path/filepath"
	"reflect"

	"gopkg.in/yaml.v3"
	"hostlier/internal/model"
)

// composeProjectNetworks lowers explicit bridge networks into shared memberships and literal peer discovery.
func composeProjectNetworks(root string, document, services map[string]*yaml.Node, apps map[string]initApp) error {
	definitions, err := composeNetworkDefinitions(document["networks"])
	// Driver-specific and external-network behavior must not silently become managed bridge networks.
	if err != nil {
		return err
	}
	project := initName(filepath.Base(root))
	if name := document["name"]; name != nil { // Explicit project names preserve intended shared resource scoping.
		project = initName(name.Value)
	}
	names := map[string]string{}
	for key := range definitions { // Normalize shared identities once and reject collisions before attaching any service.
		id := initName(project + "-" + key)
		if names[id] != "" { // Truncation and punctuation cannot merge independent security boundaries.
			return fmt.Errorf("Compose network names collide after normalization")
		}
		names[id] = key
	}
	members, err := composeNetworkMembers(services, apps, definitions)
	if err != nil { // Every membership and alias must be unambiguous before publication.
		return err
	}
	composeAssignNetworks(project, apps, definitions, members)
	return nil
}

// composeNetworkDefinitions accepts portable bridge networks with optional internal isolation.
func composeNetworkDefinitions(node *yaml.Node) (map[string]bool, error) {
	definitions := map[string]bool{"default": false}
	if node == nil { // Explicit default membership needs no separate top-level declaration.
		return definitions, nil
	}
	entries, err := composeMapping(node, "networks", nil)
	if err != nil || len(entries) > 16 { // Bound resource expansion before walking service attachments.
		return nil, fmt.Errorf("Compose networks must be a mapping of at most 16 networks")
	}
	for name, declaration := range entries { // Names identify shared security boundaries on the target server.
		if !composeNames.MatchString(name) {
			return nil, fmt.Errorf("Invalid Compose network name")
		}
		internal, err := composeNetworkDefinition(declaration)
		if err != nil { // Unsupported IPAM or driver settings cannot be weakened to ordinary connectivity.
			return nil, err
		}
		definitions[name] = internal
	}
	return definitions, nil
}

// composeNetworkDefinition keeps bridge semantics and a literal internal policy.
func composeNetworkDefinition(node *yaml.Node) (bool, error) {
	if node.Tag == "!!null" { // Null selects an ordinary bridge using Compose defaults.
		return false, nil
	}
	fields, err := composeMapping(node, "network", []string{"driver", "internal"})
	if err != nil { // External names, IPAM, custom drivers and host-specific options require an implemented backend mapping.
		return false, err
	}
	if driver := fields["driver"]; driver != nil && (driver.Tag != "!!str" || driver.Value != "bridge") {
		return false, fmt.Errorf("Compose managed networks support the bridge driver only")
	}
	internal := false
	if value := fields["internal"]; value != nil { // Invalid booleans cannot grant unintended Internet access.
		if value.Tag != "!!bool" || value.Decode(&internal) != nil {
			return false, fmt.Errorf("Compose network internal must be boolean")
		}
	}
	return internal, nil
}

// composeNetworkMembers indexes aliases by logical network and original service selector.
func composeNetworkMembers(services map[string]*yaml.Node, apps map[string]initApp, definitions map[string]bool) (map[string]map[string][]string, error) {
	members := map[string]map[string][]string{}
	for _, service := range sortedInitKeys(services) { // Only profile-enabled services acquire membership or peer identities.
		fields, _ := composeMapping(services[service], "service", nil)
		networks, err := composeServiceNetworks(fields["networks"], service)
		if err != nil {
			return nil, err
		}
		for name, aliases := range networks { // Default membership and explicit memberships use identical validation.
			if _, ok := definitions[name]; !ok {
				return nil, fmt.Errorf("Compose service refers to an undeclared network")
			}
			if members[name] == nil {
				members[name] = map[string][]string{}
			}
			members[name][service] = aliases
		}
	}
	for _, group := range members { // Shared aliases cannot be represented as a single deterministic peer target.
		if _, err := composeNetworkPeers(group, apps); err != nil {
			return nil, err
		}
	}
	return members, nil
}

// composeServiceNetworks supports short membership lists and long alias declarations.
func composeServiceNetworks(node *yaml.Node, service string) (map[string][]string, error) {
	result := map[string][]string{}
	if node == nil || (node.Kind == yaml.SequenceNode || node.Kind == yaml.MappingNode) && len(node.Content) == 0 { // Missing and empty memberships use the implicit default network.
		return map[string][]string{"default": {service}}, nil
	}
	// List and map membership forms have identical default alias semantics.
	if node.Kind == yaml.SequenceNode {
		return composeShortNetworks(node, service)
	}
	fields, err := composeMapping(node, "service networks", nil)
	if err != nil {
		return nil, err
	}
	for name, declaration := range fields { // Static addresses and link options need separate runtime support.
		aliases, err := composeNetworkAliasList(declaration)
		if err != nil {
			return nil, err
		}
		result[name] = append([]string{service}, aliases...)
	}
	return result, nil
}

// composeNetworkAliasList reads only literal DNS aliases from a service's attachment.
func composeNetworkAliasList(node *yaml.Node) ([]string, error) {
	if node.Tag == "!!null" { // Null means no additional service-local network options.
		return nil, nil
	}
	fields, err := composeMapping(node, "network attachment", []string{"aliases"})
	if err != nil {
		return nil, err
	}
	aliases := fields["aliases"]
	if aliases == nil { // The service name remains its ordinary primary network alias.
		return nil, nil
	}
	if aliases.Kind != yaml.SequenceNode || len(aliases.Content) > 63 {
		return nil, fmt.Errorf("Compose network aliases must be a bounded string list")
	}
	result := []string{}
	for _, item := range aliases.Content { // Alias values are never interpolated into shell or resolver configuration.
		if item.Tag != "!!str" || !composeNames.MatchString(item.Value) {
			return nil, fmt.Errorf("Compose network aliases must be literal DNS names")
		}
		result = append(result, item.Value)
	}
	return result, nil
}

// composeNetworkPeers requires each alias to identify exactly one application within a shared network.
func composeNetworkPeers(members map[string][]string, apps map[string]initApp) (map[string]string, error) {
	peers := map[string]string{}
	for service, aliases := range members { // Original Compose names resolve to normalized Hostlier identities.
		for _, alias := range aliases {
			if peers[alias] != "" && peers[alias] != apps[service].Name {
				return nil, fmt.Errorf("Compose shared network aliases must resolve to one service")
			}
			peers[alias] = apps[service].Name
		}
	}
	return peers, nil
}

// composeAssignNetworks gives every participant the same peer inventory without altering service dependencies.
func composeAssignNetworks(project string, apps map[string]initApp, definitions map[string]bool, members map[string]map[string][]string) {
	for name, group := range members { // Connectivity does not create artificial startup dependencies or dependency cycles.
		peers, _ := composeNetworkPeers(group, apps)
		for key, aliases := range group {
			app := apps[key]
			if app.Project.Networks == nil { // Each app owns an independent membership map.
				app.Project.Networks = map[string]model.Network{}
			}
			app.Project.Networks[initName(project+"-"+name)] = model.Network{Internal: definitions[name], Aliases: aliases, Peers: peers}
			app.Notes = append(app.Notes, "Declared Compose bridge networks retain shared membership and DNS aliases. K3s requires lowercase DNS-label aliases and reserves hostlier-endpoint and hostlier-peer.")
			apps[key] = app
		}
	}
}

// initSidecarNetworks merges aliases only when attachment cannot broaden either component's network access.
func initSidecarNetworks(parent, member *model.Project) error {
	if len(parent.Networks) != len(member.Networks) { // Different network memberships cannot be safely collapsed into one namespace.
		return fmt.Errorf("Sidecars must share the owning application's network memberships")
	}
	for key, network := range member.Networks {
		owned, exists := parent.Networks[key]
		if !exists || owned.Internal != network.Internal || !reflect.DeepEqual(owned.Peers, network.Peers) { // Alias consolidation cannot erase isolation or peer boundaries.
			return fmt.Errorf("Sidecars must share the owning application's network policies")
		}
		owned.Aliases = append(owned.Aliases, network.Aliases...)
		parent.Networks[key] = owned
	}
	member.Networks = nil
	return nil
}

// initNetworkOwners retargets peers after explicit renames and sidecar placement without losing source aliases.
func initNetworkOwners(projects map[string]model.Project, apps map[string]initApp, owners map[string]string) {
	replacements := map[string]string{}
	for key, owner := range owners { // Discovery originally derives all app identities from their source selectors.
		replacements[initName(key)] = apps[owner].Name
	}
	for key, p := range projects {
		for name, network := range p.Networks {
			for alias, peer := range network.Peers {
				if target := replacements[peer]; target != "" { // Unselected peers retain their existing independent identities.
					network.Peers[alias] = target
				}
			}
			p.Networks[name] = network
		}
		projects[key] = p
	}
}

// composeShortNetworks validates a literal network list without widening its membership.
func composeShortNetworks(node *yaml.Node, service string) (map[string][]string, error) {
	result := map[string][]string{}
	for _, name := range node.Content {
		if name.Tag != "!!str" || !composeNames.MatchString(name.Value) {
			return nil, fmt.Errorf("Compose network memberships must be literal names")
		}
		result[name.Value] = []string{service}
	}
	return result, nil
}
