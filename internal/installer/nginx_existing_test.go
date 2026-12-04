package installer

import (
	"context"
	"strings"
	"testing"
)

// TestExistingNginxInstallationPreservesExternalServices audits every installation command in coexistence mode.
func TestExistingNginxInstallationPreservesExternalServices(t *testing.T) {
	assets, err := InstallationAssets(Options{Domain: "example.com", Runtime: "k3s", Proxy: "nginx-existing"})
	if err != nil {
		t.Fatal(err)
	}
	assertNoExternalUnits(t, assets)
	if !strings.Contains(assets.Service, "--proxy nginx-existing") {
		t.Fatal(assets.Service)
	}
	if !strings.Contains(assets.Service, "NoNewPrivileges=true") || !strings.Contains(assets.Service, "ProtectHome=true") || !strings.Contains(assets.NginxCertificateService, "ExecStart=/usr/bin/certbot certonly") {
		t.Fatal("controller protections or dedicated certificate job missing")
	}
	var calls []string
	a := installationRunner{ctx: context.Background(), plan: Plan{Options: Options{Proxy: "nginx-existing", Runtime: "k3s"}, Snapshot: Snapshot{Rules: []int{80, 443}, Firewall: "ufw"}}, runOverride: func(file string, args ...string) error {
		calls = append(calls, file+" "+strings.Join(args, " "))
		return nil
	}}
	if err := a.packages(); err != nil {
		t.Fatal(err)
	}
	if err := a.firewall(); err != nil {
		t.Fatal(err)
	}
	if err := a.services(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"apt-get update",
		"apt-get install -y --no-remove --no-install-recommends logrotate ca-certificates iptables",
		"systemctl daemon-reload",
		"systemctl enable --now k3s.service",
		"systemctl is-active nginx.service",
		"systemctl enable --now hostlier.service hostlier-nginx-existing-renew.timer",
		"systemctl restart hostlier.service",
	}
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("unexpected host mutations: %v", calls)
	}
}

// assertNoExternalUnits prevents rendered installation assets from taking ownership of operator services.
func assertNoExternalUnits(t *testing.T, assets Assets) {
	t.Helper()
	if assets.NginxService != "" || assets.CaddyService != "" || assets.Caddy != "" || strings.Contains(assets.Service, "Requires=docker.service") {
		t.Fatal("external service takeover", assets)
	}
}

// TestExistingNginxCannotReplaceStandaloneInstallation requires fresh attachment instead of silent proxy migration.
func TestExistingNginxCannotReplaceStandaloneInstallation(t *testing.T) {
	p := Plan{Options: Options{Proxy: "nginx-existing"}}
	inspectProxyMigration(&p, Installation{Proxy: "nginx", OwnedNginx: true})
	if len(p.Errors) == 0 { // Fail if standalone edge silently migrated.
		t.Fatal("standalone edge silently migrated")
	}
}

// TestStandardNginxMasterCommand accepts variable-expanded standard config without adopting other masters.
func TestStandardNginxMasterCommand(t *testing.T) {
	for _, tc := range []struct {
		command string
		want    bool
	}{
		{"nginx: master process /usr/sbin/nginx -c /etc/nginx/nginx.conf\x00", true},
		{"/usr/sbin/nginx\x00-c\x00/etc/nginx/nginx.conf\x00", true},
		{"nginx: master process /usr/sbin/nginx -c /etc/nginx/custom.conf\x00", false},
		{"nginx: master process /usr/sbin/nginx -c /etc/nginx/nginx.conf -p /srv/nginx\x00", false},
		{"nginx: master process /usr/local/sbin/nginx -c /etc/nginx/nginx.conf\x00", false},
		{"nginx: master process /usr/sbin/nginx\x00", false},
	} {
		if got := standardNginxMasterCommand([]byte(tc.command)); got != tc.want {
			t.Fatalf("command %q accepted=%v, want %v", tc.command, got, tc.want)
		}
	}
}
