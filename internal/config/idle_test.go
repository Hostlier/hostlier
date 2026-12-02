package config

import (
	"hostlier/internal/model"
	"testing"
)

// TestSleepAfterContract validates the normalized policy and its deployment boundaries.
func TestSleepAfterContract(t *testing.T) {
	p := model.Project{Version: 1, Name: "web", Image: "nginx", Port: 80, Route: "web.example.test", SleepAfter: "120s"}
	got, err := ValidateProject(p)
	// Canonical durations keep equivalent deployment fingerprints stable.
	if err != nil || got.SleepAfter != "2m0s" {
		t.Fatal(got.SleepAfter, err)
	}
	// Path-based stateless HTTP routes are supported by the path-aware idle gateway.
	pathProject := p
	pathProject.Route = "web.example.test/fn/resize"
	gotPath, err := ValidateProject(pathProject)
	// Canonical path routes must pass validation with normalized sleep duration.
	if err != nil || gotPath.Route != "web.example.test/fn/resize" || gotPath.SleepAfter != "2m0s" {
		t.Fatalf("path-based sleepAfter rejected: %+v %v", gotPath, err)
	}
	// Each mutation violates a different idle policy constraint.
	for _, change := range []func(*model.Project){
		// Require an explicit interval unit.
		func(p *model.Project) { p.SleepAfter = "soon" },
		// Reject a negative idle interval.
		func(p *model.Project) { p.SleepAfter = "-10m" },
		// A manually approved zero must never wake on demand.
		func(p *model.Project) { zero := 0; p.Replicas = &zero },
		// Idle scaling cannot stop a persistent writer.
		func(p *model.Project) { p.Volumes = map[string]model.Volume{"disk": {Mount: "/data", Size: "1Gi"}} },
		// Only one policy can own replica count.
		func(p *model.Project) { p.Autoscaling = &model.Autoscaling{MinReplicas: 1, MaxReplicas: 2} },
	} {
		copy := p
		change(&copy)
		// None of these cases may grant automatic authority.
		if _, err := ValidateProject(copy); err == nil {
			t.Fatal("invalid idle policy accepted", copy)
		}
	}
}
