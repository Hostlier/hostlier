package installer

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"hostlier/internal/model"
)

// inspectCaddyBinary records any Caddy executable found on the host.
func inspectCaddyBinary(ctx context.Context, p *Plan) {
	p.Snapshot.Caddy = binaryComponent(ctx, "caddy")
}

// inspectExistingCaddy refuses any Caddy that Hostlier did not install. An
// installation record that owns Caddy (including earlier Ubuntu installs that
// used the distribution package) keeps its edge.
func inspectExistingCaddy(ctx context.Context, p *Plan) {
	if p.Proxy != "caddy" || ownedCaddyInstallation(p) {
		return
	}
	if c := p.Snapshot.Caddy; c.Installed {
		version := c.Version
		if version == "" {
			version = "of unknown version"
		}
		p.Errors = append(p.Errors, fmt.Sprintf("Caddy (%s) is already installed at %s and was not installed by Hostlier. Hostlier never takes over an existing Caddy: remove it and its caddy.service with your package manager, or install Hostlier on a server without Caddy.", version, c.Path))
	}
	if state, ok := command(ctx, "systemctl", "show", "caddy.service", "--property=LoadState", "--value"); ok && state != "" && state != "not-found" {
		p.Errors = append(p.Errors, "A caddy.service unit already exists and was not created by Hostlier. Hostlier never takes over an existing Caddy: disable it with 'systemctl disable --now caddy.service' and remove its unit file, or install Hostlier on a server without Caddy.")
	}
}

// inspectSystemd checks that host service management is available.
func inspectSystemd(ctx context.Context, p *Plan) {
	systemd, ok := command(ctx, "systemctl", "is-system-running")
	// Accept only systemd states in which installation services can be managed.
	if !ok && systemd != "degraded" && systemd != "starting" {
		state := systemd
		if state == "" {
			state = "unavailable"
		}
		p.Errors = append(p.Errors, "systemd must be running (systemctl is-system-running reports "+state+"). Resolve the reported state, for example with 'systemctl --failed', then rerun init.")
	}
}

// inspectInstallationRecord loads prior ownership and rejects backend migration.
func inspectInstallationRecord(ctx context.Context, p *Plan) {
	o := p.Options
	// An unresolved prerequisite transaction owns its cluster and swap recovery sources.
	if _, err := os.Lstat(filepath.Join(o.StateDir, "migration-preparation-active")); !os.IsNotExist(err) {
		p.Errors = append(p.Errors, "Migration preparation is unresolved; resolve or roll it back with v0.1.17 before upgrading.")
	}
	if _, err := os.Lstat(filepath.Join(o.StateDir, "migration-active")); !os.IsNotExist(err) {
		p.Errors = append(p.Errors, "Runtime migration is active; resolve or roll it back with v0.1.17 before upgrading.")
	}

	// Load prior ownership only from an existing installation record.
	if data, e := os.ReadFile(filepath.Join(o.StateDir, "installation.json")); e == nil {
		var installation Installation
		// Unreadable ownership state cannot authorize reuse.
		if json.Unmarshal(data, &installation) != nil {
			p.Errors = append(p.Errors, "Existing installation state is unreadable.")
		} else {
			p.Snapshot.Installation = &installation
			inspectProxyMigration(p, installation)
			if installation.MasterFingerprint != "" && (installation.MasterFingerprint != o.MasterFingerprint || installation.MasterURL != "" && installation.MasterURL != o.MasterURL) {
				p.Errors = append(p.Errors, "This controller is already pinned to a different master.")
			}
			// Reject automatic migration between runtime backends.
			if installation.Runtime != "" && installation.Runtime != o.Runtime {
				p.Errors = append(p.Errors, "Runtime migration is unsupported.")
			}
		}
	}
}

// inspectUnownedAssets flags existing installation files without recorded ownership.
func inspectUnownedAssets(ctx context.Context, p *Plan) {
	// Shared-edge assets cannot be claimed solely because their names start with Hostlier.
	if p.Proxy == "nginx-existing" && p.Snapshot.Installation == nil {
		for _, path := range []string{"/etc/hostlier/nginx-existing", "/etc/hostlier/nginx-existing-certificates", "/etc/nginx/conf.d/zz-hostlier.conf", "/etc/systemd/system/hostlier-nginx-existing-renew.service", "/etc/systemd/system/hostlier-nginx-existing-renew.timer", "/etc/systemd/system/hostlier-nginx-existing-cert@.service"} { // Refuse pre-existing installation assets without recorded ownership.
			if _, err := os.Lstat(path); err == nil { // Refuse pre-existing installation assets without recorded ownership.
				p.Errors = append(p.Errors, "Existing unowned coexistence asset requires review: "+path)
			}
		}
	}
	// Without recorded ownership, existing installation assets require review.
	if p.Snapshot.Installation == nil {
		// Inspect every asset that would otherwise be replaced.
		for _, path := range []string{"/etc/hostlier/caddy.json", "/etc/systemd/system/hostlier.service", "/etc/systemd/system/caddy.service", "/etc/systemd/system/caddy.service.d/hostlier.conf", model.CaddyBinaryPath} {
			// Refuse silent adoption of an existing service or edge configuration.
			if _, statErr := os.Stat(path); statErr == nil {
				p.Errors = append(p.Errors, "Existing unowned installation asset requires review: "+path)
			}
		}
	}
}

// inspectExternalK3s flags external cluster configuration requiring explicit review.
func inspectExternalK3s(ctx context.Context, p *Plan) {
	o := p.Options

	// Check cluster configuration only for k3s installation plans.
	if o.Runtime == "k3s" {
		// Inspect both the primary configuration and override directory.
		for _, path := range []string{"/etc/rancher/k3s/config.yaml", "/etc/rancher/k3s/config.yaml.d"} {
			// External cluster configuration may alter security assumptions and requires review.
			if _, e := os.Stat(path); e == nil {
				p.Errors = append(p.Errors, "Existing external k3s configuration requires explicit review: "+path)
			}
		}
	}
}

// inspectK3sVersion records the local cluster version and checks adoption eligibility.
func inspectK3sVersion(ctx context.Context, p *Plan) {
	o := p.Options

	// Inspect a cluster binary only when k3s is selected.
	if o.Runtime == "k3s" {
		p.Snapshot.K3s = installedK3sBinary(ctx)
		if !p.Snapshot.K3s.Installed && (pathExists("/usr/local/bin/k3s") || pathExists("/var/lib/rancher/k3s/server")) {
			p.Errors = append(p.Errors, "Cannot verify the existing K3s version. Recover the matching K3s binary before continuing")
		}
		if p.Snapshot.K3s.Installed && !ownedK3sInstallation(p) {
			p.Errors = append(p.Errors, "Existing k3s installation cannot be safely adopted or upgraded")
		}
	}
}

func ownedK3sInstallation(p *Plan) bool {
	_, known := k3sUpgradePath(p.Snapshot.K3s.Version)
	return known && p.Snapshot.K3s.Installed && p.Snapshot.Installation != nil && p.Snapshot.Installation.Runtime == "k3s"
}

// inspectEdgeOwnership checks occupied public ports and existing Caddy configuration.
func inspectEdgeOwnership(ctx context.Context, p *Plan) {
	p.Snapshot.Ports = []bool{occupied("80"), occupied("443")}
	inspectCaddyOwnership(p)
}

// inspectFirewall records active UFW web rules, verifies firewalld, or inspects independent ingress views.
func inspectFirewall(ctx context.Context, p *Plan) {
	ufw, ufwOK := command(ctx, "ufw", "status")
	p.Snapshot.Firewall = "none"
	if !(ufwOK && strings.Contains(ufw, "Status: active")) && firewalldActive(ctx, command) {
		p.Snapshot.Firewall = "firewalld"
		if problem := firewalldProblem(ctx, command); problem != "" {
			p.Errors = append(p.Errors, problem)
			return
		}
		p.Warnings = append(p.Warnings, "firewalld stays operator-managed; it already allows TCP 80/443 and the K3s networks 10.42.0.0/16 and 10.43.0.0/16 in the trusted zone.")
		inspectPacketFiltering(ctx, p)
		return
	}
	// Propose scoped web allow rules only when UFW is active.
	if ufwOK && strings.Contains(ufw, "Status: active") {
		p.Snapshot.Firewall = "ufw"
		// Check both HTTP certificate issuance and HTTPS application ports.
		for _, port := range []int{80, 443} {
			// Add only missing unrestricted TCP web allow rules.
			if !regexp.MustCompile(fmt.Sprintf(`(?m)^%d(/tcp)?\s+ALLOW\s+Anywhere`, port)).MatchString(ufw) {
				p.Snapshot.Rules = append(p.Snapshot.Rules, port)
			}
		}
	} else {
		inspectPacketFiltering(ctx, p)
	}
}

// inspectPlatform rejects unsupported hosts before installation approval.
func inspectPlatform(ctx context.Context, p *Plan) {
	o := p.Options

	// The distribution is recorded for display and diagnostics only.
	p.Snapshot.Distro, p.Snapshot.DistroVersion = osRelease(read("/etc/os-release"))
	p.Errors = append(p.Errors, platformProblems(observeHost(ctx))...)
	// Preview the missing privilege requirement instead of attempting mutations.
	if os.Geteuid() != 0 {
		p.Errors = append(p.Errors, "Run init as root on the target server (for example with sudo).")
	}
	// An unsupported runtime cannot reach service or package activation.
	if o.Runtime != "k3s" {
		p.Errors = append(p.Errors, "Unsupported installation runtime; only k3s is supported.")
	}
}

// describeInstallation renders the inspected changes for interactive approval.
func describeInstallation(p *Plan) {
	if p.Runtime == "k3s" {
		p.Changes = append(p.Changes, describeK3sVersion(p.Snapshot.K3s))
	}
	// Existing infrastructure is attached without taking over packages, services or firewall policy.
	if p.Proxy == "nginx-existing" {
		describeSharedInstallation(p)
		return
	}
	describeCaddyInstallation(p)
	p.Changes = append(p.Changes, "Install or verify SHA256-pinned Caddy "+CaddyBinaryVersion+" as the Hostlier-owned public edge executable")
}

// inspectPacketFiltering cross-checks nft and both textual compatibility views.
func inspectPacketFiltering(ctx context.Context, p *Plan) {
	nft, nftOK := command(ctx, "nft", "-j", "list", "ruleset")
	// A verified firewalld keeps its own table; every other table is still inspected.
	if p.Snapshot.Firewall == "firewalld" && nftOK {
		nft = string(withoutNFTTable([]byte(nft), "", "firewalld"))
	}
	iptables, iptablesOK := firewallView(ctx, "iptables")
	ip6tables, ip6tablesOK := firewallView(ctx, "ip6tables")
	ownedCluster := ownedK3sInstallation(p)
	ipv4Blocks := iptablesOK && iptablesInputFiltering(iptables, ownedCluster)
	ipv6Blocks := ip6tablesOK && iptablesInputFiltering(ip6tables, ownedCluster)
	// nft JSON omits xtables compatibility match details, including
	// comments and port lists. Trust those INPUT representations only
	// after both textual views independently match the owned rules.
	verifiedCluster := verifiedCompatibility(ownedCluster, iptablesOK, ip6tablesOK, ipv4Blocks, ipv6Blocks, nft, iptables, ip6tables)
	nftBlocks, nftErr := nftInputFiltering([]byte(nft), verifiedCluster)
	// Any blocking or undecodable ingress view requires a separately reviewed firewall.
	if nftOK && (nftErr != nil || nftBlocks) || ipv4Blocks || ipv6Blocks {
		p.Errors = append(p.Errors, "An active nftables/iptables firewall restricts inbound traffic, and Hostlier only manages UFW (or verifies firewalld). Allow inbound TCP 80 and 443 and remove other INPUT restrictions, or manage the firewall with UFW, then rerun init.")
	}
}

// verifiedCompatibility trusts opaque nft rules only after all independent views agree.
func verifiedCompatibility(owned, ipv4OK, ipv6OK, ipv4Blocks, ipv6Blocks bool, nft, ipv4, ipv6 string) bool {
	return owned && ipv4OK && ipv6OK && !ipv4Blocks && !ipv6Blocks && nftInputViewsMatch([]byte(nft), ipv4, ipv6)
}

// inspectCaddyOwnership retains the default proxy's strict ownership and listener checks.
func inspectCaddyOwnership(p *Plan) {

	owned := ownedCaddyInstallation(p)
	// Occupied web ports are safe only for the recorded supported edge.
	if (p.Snapshot.Ports[0] || p.Snapshot.Ports[1]) && !owned {
		p.Errors = append(p.Errors, "TCP 80/443 is occupied; review the existing service before installing Hostlier.")
		// Explicit Caddy selection cannot take over the existing Nginx listeners.
		if p.Snapshot.DetectedNginx {
			p.Errors = append(p.Errors, "To reuse existing Nginx, rerun init with --proxy nginx-existing; otherwise free TCP 80/443 for Caddy.")
		}
	}
}

// describeCaddyInstallation renders shared runtime actions and the default edge preview.
func describeCaddyInstallation(p *Plan) {

	o := p.Options
	p.Changes = append(p.Changes, describeRuntimeChoice(p))

	// Caddy runs from the pinned Hostlier binary under its own system account.
	if !p.Snapshot.CaddyUser {
		p.Changes = append(p.Changes, "Create the caddy system user and group for the Caddy service")
	}
	p.Changes = append(p.Changes, "Write Hostlier-owned /etc/systemd/system/caddy.service running "+model.CaddyBinaryPath+" with state in /var/lib/caddy")
	// Expose cluster networking, firewall and storage limitations in the approval preview.
	if o.Runtime == "k3s" {
		p.Changes = append(p.Changes, "Disable Traefik/ServiceLB; single-node host-gw networking; restrict NodePorts to 127/8", "Persist owned IPv4/IPv6 TCP6443/10250 management firewall guards; permit host-local and 10.42/16 pod sources, preserve SSH and unrelated rules", "Start k3s.service and hostlier-k3s-firewall.service at boot; local-path PVC requested capacity has no enforced quota")
	}
	p.Changes = append(p.Changes, "Create protected "+o.StateDir+", /etc/hostlier and /var/log/hostlier", "Configure HTTPS controller "+o.ControllerHostname+" with private loopback administration", "Install "+o.Executable+" and enable hostlier.service and caddy.service; start only Hostlier-managed runtimes", describeLogRotation(p))
	// Disclose the extra scoped pod rules required for an active UFW firewall.
	if o.Runtime == "k3s" && p.Snapshot.Firewall == "ufw" {
		p.Changes = append(p.Changes, "Allow UFW cni0 host/forward traffic scoped to pod CIDR 10.42.0.0/16; Kubernetes NetworkPolicy isolates workloads")
	}
	// Tell the approver when no web firewall rule changes are necessary.
	if len(p.Snapshot.Rules) == 0 {
		p.Changes = append(p.Changes, "No host firewall allow-rule changes needed")
	} else {
		// Describe each proposed web allow rule before approval.
		for _, port := range p.Snapshot.Rules {
			p.Changes = append(p.Changes, fmt.Sprintf("Allow inbound TCP %d from Anywhere using UFW IPv4/IPv6; preserve existing rules", port))
		}
	}
}

// ownedCaddyInstallation requires recorded Hostlier ownership of the Caddy edge.
// Records from Ubuntu installs that used the distribution package stay owned;
// their edge already runs the pinned Hostlier binary through caddy.service.
func ownedCaddyInstallation(p *Plan) bool {
	return p.Snapshot.Installation != nil && p.Snapshot.Installation.OwnedCaddy
}

// describeLogRotation reports whether the controller log is rotated.
func describeLogRotation(p *Plan) string {
	if p.Snapshot.Logrotate {
		return "Write /var/log/hostlier/hostlier.log with bounded rotation through /etc/logrotate.d/hostlier"
	}
	return "Write /var/log/hostlier/hostlier.log without rotation (logrotate is not installed)"
}
