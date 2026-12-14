package config

import (
	"path"
	"regexp"
	"strings"

	"hostlier/internal/model"
)

// validateComposeRuntimeFields bounds shared networking and server-path mounts before runtime planning.
func validateComposeRuntimeFields(p model.Project) error {
	// Unsupported workload kinds cannot silently ignore host filesystem or network access declarations.
	if len(p.Binds)+len(p.Networks) > 0 && (p.Version != 2 || p.Kind != "") {
		return invalid("Server bind mounts and shared networks require a version 2 application")
	}
	// Keep mount and peer validation independently bounded and diagnostically precise.
	if err := validateBindMounts(p); err != nil {
		return err
	}
	return validateSharedNetworks(p)
}

// validateBindMounts requires existing server path semantics and rejects shadowing other approved mounts.
func validateBindMounts(p model.Project) error {
	// Each bind is a distinct reviewed filesystem capability.
	if len(p.Binds) > 128 {
		return invalid("At most 128 server bind mounts are supported")
	}
	seen := map[string]bool{}
	// Config and volume targets participate in the same segment-aware collision contract.
	for name, bind := range p.Binds {
		if !nameRE.MatchString(name) || !serverBindPath(bind.Source) || !validConfigMount(bind.Mount) { // Paths must be literal canonical absolute paths.
			return invalid("Bind mounts require valid names and normalized absolute server source and container mount paths")
		}
		if err := validateConfigMounts(p, bind.Mount, seen); err != nil { // One bind cannot hide another bind or managed volume.
			return err
		}
		// Configuration files and scratch space cannot hide approved server paths.
		if err := validateBindOtherMounts(p, bind.Mount); err != nil {
			return err
		}
		seen[bind.Mount] = true
	}
	return nil
}

// deniedServerBindPrefixes blocks sensitive host system, kernel, runtime, and controller state trees from container bind mounts.
var deniedServerBindPrefixes = []string{
	"/etc",
	"/proc",
	"/sys",
	"/dev",
	"/run",
	"/var/run",
	"/boot",
	"/root",
	"/usr",
	"/bin",
	"/sbin",
	"/lib",
	"/lib64",
	"/var/lib/hostlier",
	"/var/lib/rancher",
	"/etc/rancher",
	"/private/etc",
	"/private/var/run",
	"/System",
	"/Library",
}

// AllowedServerBindPath validates that a canonical absolute host path is outside denied system and controller directories.
func AllowedServerBindPath(value string) bool {
	if !strings.HasPrefix(value, "/") || value == "/" || path.Clean(value) != value || strings.ContainsAny(value, "\x00$\\") {
		return false
	}
	for _, prefix := range deniedServerBindPrefixes {
		if value == prefix || strings.HasPrefix(value, prefix+"/") {
			return false
		}
	}
	return true
}

// serverBindPath excludes implicit directories, traversal, platform-dependent expansion, and sensitive host trees.
func serverBindPath(value string) bool {
	return AllowedServerBindPath(value)
}

// validateSharedNetworks bounds namespace memberships and rejects ambiguous aliases across networks.
func validateSharedNetworks(p model.Project) error {
	// Shared-network membership belongs to the whole group, never independently to one sidecar.
	if len(p.Networks) > 16 {
		return invalid("At most 16 shared networks are supported")
	}
	aliases := map[string]string{}
	// Every peer name is an approved application identity, not an arbitrary external address.
	for name, network := range p.Networks {
		if !nameRE.MatchString(name) || len(network.Aliases) == 0 || len(network.Aliases) > 64 || len(network.Peers) > 128 { // Bound each network's review and runtime expansion.
			return invalid("Invalid shared network name, aliases or peer count")
		}
		if err := validateNetworkAliases(p.Name, network, aliases); err != nil { // Different networks cannot give the same short name contradictory meanings.
			return err
		}
	}
	return nil
}

// validateNetworkAliases keeps Docker DNS names literal while checking peer ownership independently.
func validateNetworkAliases(owner string, network model.Network, seen map[string]string) error {
	// Network-local aliases must also exist in the peer inventory.
	for _, alias := range network.Aliases {
		if !networkAlias(alias) || network.Peers[alias] != owner { // An omitted peer would break portable DNS translation.
			return invalid("Network aliases must have matching peer declarations")
		}
	}
	// Repeated aliases are allowed only when they resolve to the same application.
	for alias, app := range network.Peers {
		if !networkAlias(alias) || !nameRE.MatchString(app) || seen[alias] != "" && seen[alias] != app {
			return invalid("Invalid or conflicting shared network peer aliases")
		}
		seen[alias] = app
	}
	return nil
}

// networkAlias allows literal container DNS names without interpolation or address injection.
func networkAlias(value string) bool {
	return len(value) <= 253 && regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`).MatchString(value)
}

// validateBindOtherMounts prevents host directories from shadowing managed files or bounded scratch storage.
func validateBindOtherMounts(p model.Project, mount string) error {
	for _, file := range p.Configs { // Managed files cannot be shadowed by host directories.
		if overlappingMount(mount, file.Mount) {
			return invalid("Bind mounts must not overlap managed config files")
		}
	}
	// Temporary filesystems cannot shadow server paths.
	if p.Security != nil {
		for target := range p.Security.Tmpfs {
			if overlappingMount(mount, target) {
				return invalid("Bind mounts must not overlap tmpfs mounts")
			}
		}
	}
	return nil
}
