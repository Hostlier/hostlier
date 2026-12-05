package installer

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// TestAnyLinuxDistributionAccepted admits every systemd distribution that meets the K3s requirements.
func TestAnyLinuxDistributionAccepted(t *testing.T) {
	for _, release := range []struct{ text, id, version string }{
		{"ID=ubuntu\nVERSION_ID=\"24.04\"\n", "ubuntu", "24.04"},
		{"ID=debian\nVERSION_ID=\"13\"\n", "debian", "13"},
		{"ID=fedora\nVERSION_ID=43\n", "fedora", "43"},
		{"ID=\"rocky\"\nID_LIKE=\"rhel centos fedora\"\nVERSION_ID=\"10.1\"\n", "rocky", "10.1"},
		{"ID=\"amzn\"\nVERSION_ID=\"2023\"\n", "amzn", "2023"},
		{"NAME=\"Arch Linux\"\nID=arch\n", "arch", ""},
	} {
		id, version := osRelease(release.text)
		if id != release.id || version != release.version {
			t.Fatalf("os-release parsed as %q %q, want %q %q", id, version, release.id, release.version)
		}
		for _, arch := range []string{"amd64", "arm64"} {
			if problems := platformProblems(hostFacts{GOOS: "linux", GOARCH: arch, Init: "systemd", CgroupV2: true, SELinux: "permissive"}); len(problems) != 0 {
				t.Fatalf("%s on %s rejected: %v", id, arch, problems)
			}
		}
	}
}

// TestPlatformProblemsNameTheFix rejects only real requirements, each with its remedy.
func TestPlatformProblemsNameTheFix(t *testing.T) {
	good := hostFacts{GOOS: "linux", GOARCH: "amd64", Init: "systemd", CgroupV2: true}
	for _, tc := range []struct {
		name  string
		facts func(hostFacts) hostFacts
		want  string
	}{
		{"architecture", func(f hostFacts) hostFacts { f.GOARCH = "riscv64"; return f }, "amd64 and arm64"},
		{"operating system", func(f hostFacts) hostFacts { f.GOOS = "darwin"; return f }, "run on Linux"},
		{"init system", func(f hostFacts) hostFacts { f.Init = "openrc-init"; return f }, "PID 1 is openrc-init"},
		{"cgroup v1", func(f hostFacts) hostFacts { f.CgroupV2 = false; return f }, "systemd.unified_cgroup_hierarchy=1"},
	} {
		problems := platformProblems(tc.facts(good))
		if len(problems) != 1 || !strings.Contains(problems[0], tc.want) {
			t.Fatalf("%s: %v", tc.name, problems)
		}
	}
}

// TestSELinuxEnforcingRefused stops before K3s would fail under an unconfigured policy.
func TestSELinuxEnforcingRefused(t *testing.T) {
	problems := platformProblems(hostFacts{GOOS: "linux", GOARCH: "arm64", Init: "systemd", CgroupV2: true, SELinux: "enforcing"})
	if len(problems) != 1 || !strings.Contains(problems[0], "SELinux is enforcing") || !strings.Contains(problems[0], "setenforce 0") || !strings.Contains(problems[0], "SELINUX=permissive") {
		t.Fatalf("SELinux enforcing not refused with instructions: %v", problems)
	}
	for _, mode := range []string{"permissive", "disabled", ""} {
		if problems := platformProblems(hostFacts{GOOS: "linux", GOARCH: "arm64", Init: "systemd", CgroupV2: true, SELinux: mode}); len(problems) != 0 {
			t.Fatalf("SELinux %q refused: %v", mode, problems)
		}
	}
}

// TestMissingToolActionableMessage lists the missing tools and how to install them.
func TestMissingToolActionableMessage(t *testing.T) {
	all := func(string) bool { return true }
	find := func(tool string) string {
		if tool == "useradd" {
			return "/usr/sbin/useradd"
		}
		return ""
	}
	problems := requirementProblems("k3s", true, find, all)
	if len(problems) != 1 {
		t.Fatalf("expected one tools problem: %v", problems)
	}
	for _, want := range []string{"Missing required tools: iptables, ip6tables.", "distribution's package manager", "apt install iptables", "dnf install iptables-nft", "rerun init"} {
		if !strings.Contains(problems[0], want) {
			t.Fatalf("missing %q in %q", want, problems[0])
		}
	}
	if strings.Count(problems[0], "apt install iptables") != 1 {
		t.Fatal("duplicate install hint", problems[0])
	}
	// The caddy account needs useradd only when it does not exist yet.
	none := func(string) string { return "" }
	if problems := requirementProblems("k3s", false, none, all); strings.Contains(problems[0], "useradd") {
		t.Fatal("useradd required although the caddy user exists", problems)
	}
	if problems := requirementProblems("k3s", true, none, all); !strings.Contains(problems[0], "useradd") || !strings.Contains(problems[0], "shadow-utils") {
		t.Fatal("missing useradd not reported", problems)
	}
	// A host without any CA bundle cannot download pinned binaries or obtain certificates.
	present := func(string) string { return "/usr/sbin/tool" }
	problems = requirementProblems("k3s", false, present, func(string) bool { return false })
	if len(problems) != 1 || !strings.Contains(problems[0], "ca-certificates") {
		t.Fatalf("missing CA bundle not reported: %v", problems)
	}
	if problems := requirementProblems("k3s", true, present, func(path string) bool { return path == "/etc/pki/tls/certs/ca-bundle.crt" }); len(problems) != 0 {
		t.Fatalf("Fedora/RHEL CA bundle not accepted: %v", problems)
	}
}

// TestFirewalldActiveRefusedWithInstructions names the exact firewall-cmd commands and never changes firewalld.
func TestFirewalldActiveRefusedWithInstructions(t *testing.T) {
	var calls []string
	allowed := map[string]bool{}
	run := func(_ context.Context, file string, args ...string) (string, bool) {
		call := file + " " + strings.Join(args, " ")
		calls = append(calls, call)
		if call == "systemctl is-active firewalld.service" {
			return "active", true
		}
		if allowed[call] {
			return "yes", true
		}
		return "no", false
	}
	if !firewalldActive(context.Background(), run) {
		t.Fatal("active firewalld not detected")
	}
	problem := firewalldProblem(context.Background(), run)
	for _, want := range []string{"firewalld is active", "firewall-cmd --permanent --add-port=80/tcp", "firewall-cmd --permanent --add-port=443/tcp", "firewall-cmd --permanent --zone=trusted --add-source=10.42.0.0/16", "firewall-cmd --permanent --zone=trusted --add-source=10.43.0.0/16", "firewall-cmd --reload", "systemctl disable --now firewalld"} {
		if !strings.Contains(problem, want) {
			t.Fatalf("missing %q in %q", want, problem)
		}
	}
	for _, call := range calls {
		if strings.Contains(call, "--add-") || strings.Contains(call, "--reload") {
			t.Fatal("inspection changed firewalld:", call)
		}
	}
	// Once the operator has allowed everything (services count for the web ports), firewalld is accepted.
	for _, call := range []string{"firewall-cmd --query-service=http", "firewall-cmd --query-port=443/tcp", "firewall-cmd --zone=trusted --query-source=10.42.0.0/16", "firewall-cmd --zone=trusted --query-source=10.43.0.0/16"} {
		allowed[call] = true
	}
	if problem := firewalldProblem(context.Background(), run); problem != "" {
		t.Fatal("configured firewalld refused:", problem)
	}
}

// TestFirewalldTableIgnoredOnlyForItself keeps unrelated nftables restrictions visible beside firewalld.
func TestFirewalldTableIgnoredOnlyForItself(t *testing.T) {
	firewalld := `{"table":{"family":"inet","name":"firewalld"}},{"chain":{"family":"inet","table":"firewalld","name":"filter_INPUT","hook":"input","policy":"accept"}},{"rule":{"family":"inet","table":"firewalld","chain":"filter_INPUT","expr":[{"reject":null}]}}`
	only := `{"nftables":[` + firewalld + `]}`
	if blocked, err := nftInputFiltering(withoutNFTTable([]byte(only), "", "firewalld")); blocked || err != nil {
		t.Fatalf("verified firewalld table still blocked: %v %v", blocked, err)
	}
	other := `{"nftables":[` + firewalld + `,{"chain":{"family":"inet","table":"admin","name":"in","hook":"input","policy":"drop"}}]}`
	if blocked, _ := nftInputFiltering(withoutNFTTable([]byte(other), "", "firewalld")); !blocked {
		t.Fatal("unrelated input restriction hidden by firewalld filtering")
	}
}

// TestExistingUbuntuInstallationRecordsStillAccepted keeps installs that used the Ubuntu Caddy package working.
func TestExistingUbuntuInstallationRecordsStillAccepted(t *testing.T) {
	var caddyRecord Installation
	if err := json.Unmarshal([]byte(`{"runtime":"k3s","hostname":"hostlier.example.com","controllerHostname":"hostlier.example.com","ownedCaddy":true,"completed":["collector-image","packages","configuration","firewall","k3s","services"],"firewallRules":[80,443],"ready":true}`), &caddyRecord); err != nil {
		t.Fatal(err)
	}
	p := Plan{Options: Options{Runtime: "k3s", Proxy: "caddy"}, Snapshot: Snapshot{Installation: &caddyRecord, Caddy: Component{Installed: true, Version: "2.6.2", Path: "/usr/bin/caddy"}, CaddyUser: true, Ports: []bool{true, true}}}
	inspectProxyMigration(&p, caddyRecord)
	inspectExistingCaddy(context.Background(), &p)
	inspectCaddyOwnership(&p)
	if len(p.Errors) != 0 || !ownedCaddyInstallation(&p) {
		t.Fatalf("recorded Ubuntu Caddy installation refused: %v", p.Errors)
	}
	var calls []string
	var ownedArgument bool
	a := installationRunner{ctx: context.Background(), plan: p, caddyBinaryOverride: func(_ context.Context, owned bool) error {
		ownedArgument = owned
		return nil
	}, runOverride: func(file string, args ...string) error {
		calls = append(calls, file+" "+strings.Join(args, " "))
		return nil
	}}
	if err := a.packages(); err != nil || len(calls) != 0 || !ownedArgument {
		t.Fatalf("re-init of a recorded install ran %v (owned %v): %v", calls, ownedArgument, err)
	}

	// The same Caddy without a Hostlier record is never adopted.
	fresh := Plan{Options: Options{Runtime: "k3s", Proxy: "caddy"}, Snapshot: Snapshot{Caddy: Component{Installed: true, Version: "v2.10.0", Path: "/usr/bin/caddy"}, Ports: []bool{false, false}}}
	inspectExistingCaddy(context.Background(), &fresh)
	if len(fresh.Errors) == 0 || !strings.Contains(fresh.Errors[0], "never takes over an existing Caddy") || !strings.Contains(fresh.Errors[0], "/usr/bin/caddy") {
		t.Fatalf("foreign Caddy not refused: %v", fresh.Errors)
	}

	// The user's nginx-existing record keeps its proxy and is not asked about Caddy.
	nginxRecord := Installation{Proxy: "nginx-existing", Runtime: "k3s", ControllerHostname: "hostlier.example.com"}
	shared := Plan{Options: Options{Runtime: "k3s", Proxy: "nginx-existing"}, Snapshot: Snapshot{Installation: &nginxRecord, Caddy: Component{Installed: true, Path: "/usr/bin/caddy"}}}
	inspectProxyMigration(&shared, nginxRecord)
	inspectExistingCaddy(context.Background(), &shared)
	if len(shared.Errors) != 0 {
		t.Fatalf("nginx-existing record refused: %v", shared.Errors)
	}
}

// TestLogRotationIsOptional describes rotation only where logrotate is installed.
func TestLogRotationIsOptional(t *testing.T) {
	with := Plan{Snapshot: Snapshot{Logrotate: true}}
	without := Plan{}
	if !strings.Contains(describeLogRotation(&with), "/etc/logrotate.d/hostlier") || !strings.Contains(describeLogRotation(&without), "without rotation") {
		t.Fatal(describeLogRotation(&with), describeLogRotation(&without))
	}
	a := installationRunner{plan: without}
	if err := a.logRotation(); err != nil {
		t.Fatal("missing logrotate must not fail installation:", err)
	}
}

// TestFirewalldQueryIgnoresZoneAdvisory reproduces Rocky 9, where firewall-cmd prints
// a default-zone advisory on stdout before "yes" when no interface is in that zone.
func TestFirewalldQueryIgnoresZoneAdvisory(t *testing.T) {
	advisory := "You're performing an operation over default zone ('public'),\nbut your connections/interfaces are in zone 'trusted' (see --get-active-zones)\nYou most likely need to use --zone=trusted option.\n\n"
	run := func(_ context.Context, name string, args ...string) (string, bool) {
		switch args[len(args)-1] {
		case "--query-service=http", "--query-service=https", "--query-source=10.42.0.0/16", "--query-source=10.43.0.0/16":
			return advisory + "yes", true
		}
		return advisory + "no", false
	}
	if problem := firewalldProblem(context.Background(), run); problem != "" {
		t.Fatalf("allowed services rejected because of the zone advisory: %s", problem)
	}
	if answeredYes("yes", false) || answeredYes(advisory+"no", true) {
		t.Fatal("answeredYes must require both exit status 0 and a final yes")
	}
}
