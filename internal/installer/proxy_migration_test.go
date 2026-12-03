package installer

import (
	"strings"
	"testing"
)

// TestProxyMigrationRefused preserves the recorded edge rather than replacing it implicitly.
func TestProxyMigrationRefused(t *testing.T) {
	plan := Plan{Options: Options{Proxy: "nginx-existing"}}
	inspectProxyMigration(&plan, Installation{OwnedCaddy: true})
	if len(plan.Errors) == 0 {
		t.Fatal("legacy Caddy silently adopted as nginx-existing")
	}
	plan = Plan{Options: Options{Proxy: "caddy"}}
	inspectProxyMigration(&plan, Installation{Proxy: "nginx-existing"})
	if len(plan.Errors) == 0 {
		t.Fatal("nginx-existing silently adopted as Caddy")
	}
}

// TestRemovedProxyModesNamed gives servers on a removed mode an actionable error instead of a generic one.
func TestRemovedProxyModesNamed(t *testing.T) {
	for _, removed := range []string{"nginx", "nginx-gateway"} {
		plan := Plan{Options: Options{Proxy: "nginx-existing"}}
		inspectProxyMigration(&plan, Installation{Proxy: removed})
		if len(plan.Errors) != 1 || !strings.Contains(plan.Errors[0], "removed "+removed) {
			t.Fatalf("%s: %v", removed, plan.Errors)
		}
	}
	if _, err := installationProxyAssets(Options{Proxy: "nginx"}, Assets{}, nil); err == nil {
		t.Fatal("removed nginx mode produced installation assets")
	}
}
