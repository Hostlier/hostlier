package controller

import (
	"hostlier/internal/model"
	"testing"
)

// TestComposeAccessRequiresOwner prevents stateless deployment credentials from acquiring host files or peer networks.
func TestComposeAccessRequiresOwner(t *testing.T) {
	binds := map[string]model.BindMount{"data": {Source: "/srv/private", Mount: "/data"}}
	networks := map[string]model.Network{"private": {Aliases: []string{"app"}, Peers: map[string]string{"app": "app", "db": "db"}}}
	projects := []model.Project{{Binds: binds}, {Networks: networks}, {Sidecars: map[string]model.Project{"helper": {Binds: binds}}}}
	// Neither preparation nor auto-approval can treat these capabilities as ordinary stateless code.
	for _, project := range projects {
		if scopedProject(project, nil) || statelessPlan(Plan{ID: "plan", Spec: project}) {
			t.Fatal("scoped deployment acquired host or peer access")
		}
	}
}
