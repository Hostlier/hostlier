package installer

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAutomaticInstallationChoices checks automatic coexistence and explicit proxy selection across host layouts.
func TestAutomaticInstallationChoices(t *testing.T) {
	cases := []struct {
		name, runtime, proxy   string
		nginx                  bool
		wantRuntime, wantProxy string
	}{
		{"empty", "", "", false, "k3s", "caddy"},
		{"nginx only", "", "", true, "k3s", "nginx-existing"},
		{"explicit auto", "auto", "auto", true, "k3s", "nginx-existing"},
		{"explicit existing nginx", "", "nginx-existing", true, "k3s", "nginx-existing"},
		{"explicit caddy", "", "caddy", true, "k3s", "caddy"},
		{"k3s empty", "k3s", "", false, "k3s", "caddy"},
		{"k3s nginx", "k3s", "", true, "k3s", "nginx-existing"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := resolveDetectedOptions(Options{Runtime: tc.runtime, Proxy: tc.proxy}, nil, hostDetection{Nginx: tc.nginx})
			if o.Runtime != tc.wantRuntime || o.Proxy != tc.wantProxy {
				t.Fatalf("got runtime=%s proxy=%s", o.Runtime, o.Proxy)
			}
		})
	}
}

// TestExplicitCaddyRejectsOccupiedNginxPorts keeps explicit selection from taking over existing sites.
func TestExplicitCaddyRejectsOccupiedNginxPorts(t *testing.T) {
	// Either public listener is enough to block a fresh Caddy installation.
	for _, ports := range [][]bool{{true, false}, {false, true}, {true, true}} {
		o := resolveDetectedOptions(Options{Proxy: "caddy"}, nil, hostDetection{Nginx: true})
		p := Plan{Options: o, Snapshot: Snapshot{DetectedNginx: true, Ports: ports}}
		inspectCaddyOwnership(&p)
		message := strings.Join(p.Errors, "\n")
		// Both the conflict and the explicit coexistence option must reach the preview.
		if p.Proxy != "caddy" || !strings.Contains(message, "TCP 80/443 is occupied") || !strings.Contains(message, "--proxy nginx-existing") {
			t.Fatalf("occupied Nginx listeners were not rejected with guidance: %+v", p)
		}
	}
}

// TestInstallationRuntimePolicy covers fresh admission and upgrades using recorded ownership.
func TestInstallationRuntimePolicy(t *testing.T) {
	for _, c := range []struct {
		name, flag string
		installed  *Installation
		allowed    bool
	}{
		{"fresh omitted", "", nil, true},
		{"fresh auto", "auto", nil, true},
		{"fresh k3s", "k3s", nil, true},
		{"fresh docker rejected", "docker", nil, false},
		{"standalone containerd rejected", "containerd", nil, false},
		{"recorded docker omitted rejected", "", &Installation{Runtime: "docker"}, false},
		{"recorded docker auto rejected", "auto", &Installation{Runtime: "docker"}, false},
		{"recorded docker flag rejected", "docker", &Installation{Runtime: "docker"}, false},
		{"recorded docker to k3s rejected", "k3s", &Installation{Runtime: "docker"}, false},
		{"k3s omitted", "", &Installation{Runtime: "k3s"}, true},
		{"k3s auto", "auto", &Installation{Runtime: "k3s"}, true},
		{"k3s verified update", "k3s", &Installation{Runtime: "k3s"}, true},
		{"k3s to docker rejected", "docker", &Installation{Runtime: "k3s"}, false},
		{"incomplete record rejected", "", &Installation{}, false},
	} {
		// Exercise the same resolver followed by the same admission policy as Inspect.
		t.Run(c.name, func(t *testing.T) {
			o := resolveDetectedOptions(Options{Runtime: c.flag}, c.installed, hostDetection{})
			if err := validateInstallationRuntime(o, c.installed); (err == nil) != c.allowed {
				t.Fatalf("runtime %q: %v; admission wanted=%v", o.Runtime, err, c.allowed)
			}
		})
	}
}

// TestFreshInstallationRejectsUnrecordedState protects workload ledgers and existing controller units.
func TestFreshInstallationRejectsUnrecordedState(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"state.db", "state.json", "runtime-docker.json", "resources-k3s.json", "hostlier.service"} {
		// Use isolated paths for each existing ownership signal.
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := checkFreshInstallationState(dir, filepath.Join(dir, "hostlier.service")); err == nil {
				t.Fatal("unrecorded installation accepted")
			}
		})
	}
	// A pre-provisioned node security policy is a legitimate fresh configuration.
	if err := os.WriteFile(filepath.Join(root, "k3s-security.json"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkFreshInstallationState(root, filepath.Join(root, "hostlier.service")); err != nil {
		t.Fatal(err)
	}
}

// TestAutomaticRetryRetainsOwnership checks current and legacy manifests with Nginx present.
func TestAutomaticRetryRetainsOwnership(t *testing.T) {
	records := []Installation{
		{Runtime: "k3s", Proxy: "caddy"},
		{Runtime: "k3s", Proxy: "nginx-existing"},
	}
	for _, installed := range records {
		data, _ := json.Marshal(installed)
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "installation.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
		loaded, err := readInstallation(dir)
		if err != nil {
			t.Fatal(err)
		}
		o := resolveDetectedOptions(Options{}, loaded, hostDetection{Nginx: true})
		if o.Runtime != installed.Runtime || o.Proxy != installed.Proxy {
			t.Fatalf("ownership changed: %+v -> %+v", installed, o)
		}
	}
	legacy := resolveDetectedOptions(Options{}, &Installation{Runtime: "k3s"}, hostDetection{Nginx: true})
	if legacy.Proxy != "caddy" {
		t.Fatal("legacy Caddy installation changed")
	}
}

// TestAutomaticRetryRestoresIdentity lets an installed controller preview an upgrade without repeated identity flags.
func TestAutomaticRetryRestoresIdentity(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	data, err := json.Marshal(Installation{Runtime: "k3s", Proxy: "nginx-existing", ControllerHostname: "control.example.com", Ready: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "installation.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("version: 1\ndomains:\n  - example.com\n  - apps.example.com\n"), 0600); err != nil {
		t.Fatal(err)
	}
	requested := Options{StateDir: dir, ConfigPath: configPath}
	resolved, _, err := detectInstallation(context.Background(), requested)
	if err != nil || resolved.Domain != "example.com" || resolved.ControllerHostname != "control.example.com" || resolved.Runtime != "k3s" || resolved.Proxy != "nginx-existing" {
		t.Fatal("installed identity was not restored", resolved, err)
	}
	// Explicit choices remain authoritative for a separately reviewed change.
	requested.Domain, requested.ControllerHostname = "other.example.com", "other-control.example.com"
	resolved, _, err = detectInstallation(context.Background(), requested)
	if err != nil || resolved.Domain != requested.Domain || resolved.ControllerHostname != requested.ControllerHostname {
		t.Fatal("explicit identity was replaced", resolved, err)
	}
	// An incomplete installation needs a clear repair instruction when its domain file is gone.
	if err := os.Remove(configPath); err != nil {
		t.Fatal(err)
	}
	requested.Domain = ""
	if _, _, err := detectInstallation(context.Background(), requested); err == nil || !strings.Contains(err.Error(), "--domain") {
		t.Fatal("missing installed domain was silently ignored", err)
	}
}

// TestReadInstallationFailsClosed prevents corrupt state from triggering automatic takeover.
func TestReadInstallationFailsClosed(t *testing.T) {
	for _, contents := range []string{"not json", "null", `{"runtime":"docker"}`} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "installation.json"), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := detectInstallation(context.Background(), Options{StateDir: dir}); err == nil {
			t.Fatal("corrupt or removed-runtime state ignored", contents)
		}
	}
}

// TestDetectionRecognizesResidualConfiguration prevents inactive installations from being overwritten.
func TestDetectionRecognizesResidualConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nginx.conf")
	// A configuration file alone is sufficient evidence of external ownership.
	if err := os.WriteFile(path, []byte("# operator configuration"), 0600); err != nil {
		t.Fatal(err)
	}
	// Presence must be detected even without package, binary or running-service evidence.
	if !detectComponent(context.Background(), "unused-test-service", nil, nil, []string{path}) {
		t.Fatal("existing configuration ignored")
	}
	o := resolveDetectedOptions(Options{}, nil, hostDetection{Nginx: true})
	// An unsupported or stopped instance requires coexistence validation, never replacement.
	if o.Proxy != "nginx-existing" {
		t.Fatal("detected Nginx was not selected for coexistence")
	}
}

// recordedInstallationCommands executes only injectable command recorders, never privileged host tools.
func recordedInstallationCommands(t *testing.T, o Options) []string {
	t.Helper()
	var calls []string
	// Even a stale firewall rule in the plan must not mutate an externally managed host policy.
	a := installationRunner{ctx: context.Background(), plan: Plan{Options: o, Snapshot: Snapshot{Firewall: "ufw", Rules: []int{80, 443}}}, caddyBinaryOverride: func(context.Context, bool) error { return nil }, runOverride: func(file string, args ...string) error {
		calls = append(calls, file+" "+strings.Join(args, " "))
		return nil
	}}
	// These stages cover all dependency and service mutations affected by independent detection.
	for _, stage := range []func() error{a.packages, a.firewall, a.services} {
		// A failed stage invalidates the command audit.
		if err := stage(); err != nil {
			t.Fatal(err)
		}
	}
	return calls
}

// TestNginxOnlyInstallsK3s verifies fresh coexistence with the operator's Nginx.
func TestNginxOnlyInstallsK3s(t *testing.T) {
	o := resolveDetectedOptions(Options{Domain: "example.com"}, nil, hostDetection{Nginx: true})
	calls := strings.Join(recordedInstallationCommands(t, o), "\n")
	// K3s supplies the runtime without touching Docker.
	if strings.Contains(calls, "docker") || !strings.Contains(calls, "systemctl enable --now k3s.service") {
		t.Fatal(calls)
	}
	// Existing Nginx receives only read-only readiness checks at installation service stages.
	if strings.Contains(calls, "restart nginx.service") || strings.Contains(calls, "disable --now nginx.service") || strings.Contains(calls, "enable --now nginx.service") {
		t.Fatal("external Nginx changed", calls)
	}
}

// TestExplicitK3sKeepsExistingNginx verifies k3s + nginx-existing assets and commands.
func TestExplicitK3sKeepsExistingNginx(t *testing.T) {
	o := resolveDetectedOptions(Options{Domain: "example.com", Runtime: "k3s"}, nil, hostDetection{Nginx: true})
	calls := strings.Join(recordedInstallationCommands(t, o), "\n")
	if strings.Contains(calls, "docker") || !strings.Contains(calls, "enable --now k3s.service") {
		t.Fatal(calls)
	}
	assets, err := InstallationAssets(o)
	if err != nil || !strings.Contains(assets.Service, "--runtime k3s") || !strings.Contains(assets.Service, "--proxy nginx-existing") {
		t.Fatal(assets.Service, err)
	}
}
