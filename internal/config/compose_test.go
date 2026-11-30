package config

import (
	"hostlier/internal/model"
	"testing"
)

// composeConfigFixture supplies a valid application with explicit host access and shared discovery.
func composeConfigFixture() model.Project {
	p := workloadFixture()
	p.Binds = map[string]model.BindMount{"data": {Source: "/srv/project/data", Mount: "/data", ReadOnly: true}}
	p.Networks = map[string]model.Network{"project-backend": {Internal: true, Aliases: []string{"web"}, Peers: map[string]string{"web": "web", "db": "database"}}}
	return p
}

// TestComposeRuntimeFieldValidation prevents unrepresentable workloads and conflicting filesystem capabilities.
func TestComposeRuntimeFieldValidation(t *testing.T) {
	if _, err := ValidateProject(composeConfigFixture()); err != nil { // Ordinary existing server paths and peer aliases are valid version-two inputs.
		t.Fatal(err)
	}
	cases := map[string]func(*model.Project){
		"legacy":              func(p *model.Project) { p.Version = 1 },
		"relative source":     func(p *model.Project) { p.Binds["data"] = model.BindMount{Source: "./data", Mount: "/data"} },
		"noncanonical source": func(p *model.Project) { p.Binds["data"] = model.BindMount{Source: "/srv/../data", Mount: "/data"} },
		"root source":         func(p *model.Project) { p.Binds["data"] = model.BindMount{Source: "/", Mount: "/data"} },
		"kernel target":       func(p *model.Project) { p.Binds["data"] = model.BindMount{Source: "/srv/data", Mount: "/proc/data"} },
		"volume overlap":      func(p *model.Project) { p.Volumes = map[string]model.Volume{"db": {Mount: "/data/db", Size: "1Gi"}} },
		"config overlap": func(p *model.Project) {
			p.Configs = map[string]model.ConfigFile{"conf": {Mount: "/data/conf", Content: "ok"}}
		},
		"multiwriter":     func(p *model.Project) { n := 2; p.Replicas = &n },
		"alias ownership": func(p *model.Project) { p.Networks["project-backend"].Peers["web"] = "other" },
		"conflicting DNS": func(p *model.Project) {
			p.Networks["other"] = model.Network{Aliases: []string{"web"}, Peers: map[string]string{"web": "web", "db": "other-db"}}
		},
		"sidecar networking": func(p *model.Project) {
			member := p.Sidecars["agent"]
			member.Networks = p.Networks
			p.Sidecars["agent"] = member
		},
		"service cron":    func(p *model.Project) { p.Cron = map[string]model.CronSchedule{"cleanup": {}} },
		"standalone cron": func(p *model.Project) { p.Kind = model.CronKind },
	}
	for name, change := range cases { // Each mutation starts from an independent set of maps.
		t.Run(name, func(t *testing.T) {
			p := composeConfigFixture()
			change(&p)
			if _, err := ValidateProject(p); err == nil {
				t.Fatal("invalid runtime capability accepted")
			}
		})
	}
}

// TestComposeServiceCronKeepsApplicationCapabilities preserves the existing separate-job inheritance contract.
func TestComposeServiceCronKeepsApplicationCapabilities(t *testing.T) {
	p := composeConfigFixture()
	p.Cron = map[string]model.CronSchedule{"cleanup": {Schedule: "0 * * * *", Command: []string{"cleanup"}}}
	result, err := ValidateProject(p)
	if err != nil || len(result.Cron) != 1 || len(result.Binds) != 1 || len(result.Networks) != 1 { // Adding a cron cannot erase or invalidate the application's existing mount and network declarations.
		t.Fatal("cron changed application capabilities", err)
	}
	job := model.ServiceCronProject(result, result.Cron["cleanup"])
	if len(job.Binds) != 0 || len(job.Networks) != 0 { // A separate batch workload does not implicitly acquire the primary's filesystem or network namespace.
		t.Fatal("cron implicitly acquired application capabilities")
	}
}
