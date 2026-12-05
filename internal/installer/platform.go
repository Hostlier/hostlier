package installer

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
)

// standardToolDirectories covers the sbin and bin layouts of the common
// distributions, so a sudo PATH without /usr/sbin does not hide a tool.
var standardToolDirectories = []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"}

// caBundles are the system trust stores read by Go, Caddy and containerd.
var caBundles = []string{
	"/etc/ssl/certs/ca-certificates.crt",                // Debian, Ubuntu, Arch
	"/etc/pki/tls/certs/ca-bundle.crt",                  // Fedora, RHEL family, Amazon Linux
	"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem", // RHEL family
	"/etc/ssl/ca-bundle.pem",                            // openSUSE
	"/etc/ssl/cert.pem",
}

// findTool resolves a host executable from PATH or the standard system directories.
func findTool(name string) string {
	if path, err := exec.LookPath(name); err == nil {
		return path
	}
	for _, dir := range standardToolDirectories {
		path := filepath.Join(dir, name)
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode()&0111 != 0 {
			return path
		}
	}
	return ""
}

// osRelease reads ID and VERSION_ID from os-release text for display and diagnostics only.
func osRelease(text string) (id, version string) {
	for _, line := range strings.Split(text, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		value = strings.Trim(value, `"'`)
		switch key {
		case "ID":
			id = value
		case "VERSION_ID":
			version = value
		}
	}
	return id, version
}

// hostFacts holds the read-only observations that decide platform support.
type hostFacts struct {
	GOOS, GOARCH string
	// Init is the command name of PID 1.
	Init     string
	CgroupV2 bool
	// SELinux is enforcing, permissive, disabled or empty when SELinux is absent.
	SELinux string
}

// observeHost collects platform facts without changing the host.
func observeHost(ctx context.Context) hostFacts {
	f := hostFacts{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
	if f.GOOS != "linux" {
		return f
	}
	f.Init = strings.TrimSpace(read("/proc/1/comm"))
	_, err := os.Stat("/sys/fs/cgroup/cgroup.controllers")
	f.CgroupV2 = err == nil
	f.SELinux = selinuxMode(ctx)
	return f
}

// selinuxMode prefers the kernel interface and falls back to getenforce.
func selinuxMode(ctx context.Context) string {
	switch strings.TrimSpace(read("/sys/fs/selinux/enforce")) {
	case "1":
		return "enforcing"
	case "0":
		return "permissive"
	}
	if out, ok := command(ctx, "getenforce"); ok {
		return strings.ToLower(strings.TrimSpace(out))
	}
	return ""
}

// platformProblems names each unmet platform requirement and how to fix it.
// Any Linux distribution is accepted when it boots with systemd and offers
// what K3s needs; the distribution itself is not checked.
func platformProblems(f hostFacts) []string {
	if f.GOOS != "linux" {
		return []string{"Hostlier controllers run on Linux; this host runs " + f.GOOS + ". Run init on the Linux server that will host the controller."}
	}
	var problems []string
	if f.GOARCH != "amd64" && f.GOARCH != "arm64" {
		problems = append(problems, "Hostlier controllers support amd64 and arm64 CPUs; this host is "+f.GOARCH+".")
	}
	if f.Init != "systemd" {
		init := f.Init
		if init == "" {
			init = "unknown"
		}
		problems = append(problems, "systemd must be the init system (PID 1 is "+init+"). Hostlier installs systemd units; use a distribution that boots with systemd.")
	}
	if !f.CgroupV2 {
		problems = append(problems, "K3s "+K3sVersion+" needs cgroup v2 (the unified hierarchy), but /sys/fs/cgroup/cgroup.controllers is missing. Add systemd.unified_cgroup_hierarchy=1 to the kernel command line and reboot, or use a distribution release that defaults to cgroup v2.")
	}
	if f.SELinux == "enforcing" {
		problems = append(problems, "SELinux is enforcing. Hostlier's K3s setup does not yet configure SELinux (that needs the container-selinux and k3s-selinux policy packages and K3s's --selinux flag). Switch SELinux to permissive: run 'setenforce 0' and set SELINUX=permissive in /etc/selinux/config, then rerun init.")
	}
	return problems
}

// toolHints names the package that provides each required tool on common distributions.
var toolHints = map[string]string{
	"iptables":  "iptables (Debian/Ubuntu: apt install iptables; Fedora/RHEL/Amazon Linux: dnf install iptables-nft; Arch: pacman -S iptables-nft; openSUSE: zypper install iptables)",
	"ip6tables": "iptables (Debian/Ubuntu: apt install iptables; Fedora/RHEL/Amazon Linux: dnf install iptables-nft; Arch: pacman -S iptables-nft; openSUSE: zypper install iptables)",
	"useradd":   "the shadow utilities (Debian/Ubuntu: passwd; Fedora/RHEL/Amazon Linux: shadow-utils; Arch: shadow), or create the caddy system user and group yourself",
}

// requirementProblems names missing tools and files that Hostlier no longer
// installs through a package manager. find resolves a tool path; exists checks a file.
func requirementProblems(runtimeName string, needUseradd bool, find func(string) string, exists func(string) bool) []string {
	var problems []string
	tools := []string{}
	if runtimeName == "k3s" {
		// The K3s management guard runs the host's IPv4 and IPv6 tools.
		tools = append(tools, "iptables", "ip6tables")
	}
	if needUseradd {
		tools = append(tools, "useradd")
	}
	var missing []string
	hints := []string{}
	for _, tool := range tools {
		if find(tool) == "" {
			missing = append(missing, tool)
			if hint := toolHints[tool]; !contains(hints, hint) {
				hints = append(hints, hint)
			}
		}
	}
	if len(missing) > 0 {
		problems = append(problems, fmt.Sprintf("Missing required tools: %s. Hostlier does not install packages; install %s with your distribution's package manager, then rerun init.", strings.Join(missing, ", "), strings.Join(hints, "; and ")))
	}
	found := false
	for _, bundle := range caBundles {
		if exists(bundle) {
			found = true
			break
		}
	}
	if !found {
		problems = append(problems, "No system CA certificate bundle was found (checked "+strings.Join(caBundles, ", ")+"). Install the ca-certificates package with your distribution's package manager, then rerun init.")
	}
	return problems
}

func contains(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}

// fileExists reports whether a path exists, following symlinks.
func fileExists(path string) bool { _, err := os.Stat(path); return err == nil }

// caddyUserExists reports whether the caddy system account is already present.
func caddyUserExists() bool {
	if _, err := user.Lookup("caddy"); err != nil {
		return false
	}
	_, err := user.LookupGroup("caddy")
	return err == nil
}

// inspectRequirements checks distribution-neutral prerequisites in preflight.
func inspectRequirements(ctx context.Context, p *Plan) {
	if p.Proxy == "caddy" {
		p.Snapshot.CaddyUser = caddyUserExists()
	}
	// Other packages create /etc/logrotate.d, so the directory alone does not mean anything rotates logs.
	p.Snapshot.Logrotate = fileExists("/etc/logrotate.d") && findTool("logrotate") != ""
	p.Errors = append(p.Errors, requirementProblems(p.Runtime, p.Proxy == "caddy" && !p.Snapshot.CaddyUser, findTool, fileExists)...)
	if !p.Snapshot.Logrotate {
		p.Warnings = append(p.Warnings, "logrotate is not installed, so /var/log/hostlier/hostlier.log will not be rotated. Install logrotate with your distribution's package manager and rerun init to add rotation.")
	}
}

// firewalldRule is one firewalld setting Hostlier needs when firewalld stays active.
type firewalldRule struct {
	Query, Fix []string
	Alternate  []string
}

// firewalldRules are the web ports and K3s networks firewalld must allow.
var firewalldRules = []firewalldRule{
	{Query: []string{"--query-port=80/tcp"}, Alternate: []string{"--query-service=http"}, Fix: []string{"--permanent", "--add-port=80/tcp"}},
	{Query: []string{"--query-port=443/tcp"}, Alternate: []string{"--query-service=https"}, Fix: []string{"--permanent", "--add-port=443/tcp"}},
	{Query: []string{"--zone=trusted", "--query-source=10.42.0.0/16"}, Fix: []string{"--permanent", "--zone=trusted", "--add-source=10.42.0.0/16"}},
	{Query: []string{"--zone=trusted", "--query-source=10.43.0.0/16"}, Fix: []string{"--permanent", "--zone=trusted", "--add-source=10.43.0.0/16"}},
}

// firewalldActive reports whether firewalld manages the host firewall.
func firewalldActive(ctx context.Context, run func(context.Context, string, ...string) (string, bool)) bool {
	state, ok := run(ctx, "systemctl", "is-active", "firewalld.service")
	return ok && state == "active"
}

// firewalldProblem verifies, without changing firewalld, that it admits the web
// ports and the K3s pod and service networks; otherwise it lists the exact commands.
func firewalldProblem(ctx context.Context, run func(context.Context, string, ...string) (string, bool)) string {
	var fixes []string
	for _, rule := range firewalldRules {
		if out, ok := run(ctx, "firewall-cmd", rule.Query...); answeredYes(out, ok) {
			continue
		}
		if rule.Alternate != nil {
			if out, ok := run(ctx, "firewall-cmd", rule.Alternate...); answeredYes(out, ok) {
				continue
			}
		}
		fixes = append(fixes, "firewall-cmd "+strings.Join(rule.Fix, " "))
	}
	if len(fixes) == 0 {
		return ""
	}
	fixes = append(fixes, "firewall-cmd --reload")
	return "firewalld is active and Hostlier does not change firewalld rules. Allow the web ports and the K3s pod/service networks, then rerun init: " + strings.Join(fixes, "; ") + ". Alternatively stop firewalld with 'systemctl disable --now firewalld'."
}

// withoutNFTTable drops one table's entries (in every family when family is empty)
// so a verified firewalld ruleset is not mistaken for an unknown firewall; every
// other table is still inspected.
func withoutNFTTable(raw []byte, family, table string) []byte {
	var document struct {
		NFTables []map[string]json.RawMessage `json:"nftables"`
	}
	if json.Unmarshal(raw, &document) != nil || document.NFTables == nil {
		return raw
	}
	kept := document.NFTables[:0]
	for _, entry := range document.NFTables {
		drop := false
		for kind, body := range entry {
			var object struct{ Family, Table, Name string }
			if json.Unmarshal(body, &object) != nil {
				continue
			}
			owner := object.Table
			if kind == "table" {
				owner = object.Name
			}
			if (family == "" || object.Family == family) && owner == table {
				drop = true
			}
		}
		if !drop {
			kept = append(kept, entry)
		}
	}
	document.NFTables = kept
	filtered, err := json.Marshal(document)
	if err != nil {
		return raw
	}
	return filtered
}

// answeredYes reads a firewall-cmd --query result. firewall-cmd can print a
// zone advisory on stdout before the answer, so only the last line counts.
func answeredYes(out string, ok bool) bool {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return ok && strings.TrimSpace(lines[len(lines)-1]) == "yes"
}
