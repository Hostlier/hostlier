package config

import (
	"os"
	"path/filepath"
	"testing"

	"hostlier/internal/model"
)

func TestValidateProjectIngress(t *testing.T) {
	base := func(mode, route, kind string) model.Project {
		p := model.Project{
			Version: 1,
			Name:    "shop",
			Image:   "ghcr.io/example/shop:v1",
			Port:    8080,
			Route:   route,
			Kind:    kind,
		}
		if mode != "" {
			p.Ingress = &model.Ingress{Mode: mode}
		}
		return p
	}

	got, err := ValidateProject(base("relay", "shop.apps.example.com", ""))
	if err != nil {
		t.Fatalf("expected valid relay project, got %v", err)
	}
	if !model.Relayed(got) {
		t.Fatalf("expected Relayed(got) to be true, got %+v", got.Ingress)
	}

	got, err = ValidateProject(base("DIRECT", "shop.apps.example.com", ""))
	if err != nil {
		t.Fatalf("expected valid direct project, got %v", err)
	}
	if model.Relayed(got) || got.Ingress == nil || got.Ingress.Mode != model.IngressModeDirect {
		t.Fatalf("expected normalized direct ingress, got %+v", got.Ingress)
	}

	if _, err := ValidateProject(base("invalid", "shop.apps.example.com", "")); err == nil {
		t.Fatal("expected invalid ingress.mode to fail")
	}

	// Private workload with no route cannot use relay ingress.
	if _, err := ValidateProject(base("relay", "", "")); err == nil {
		t.Fatal("expected relay ingress without public route to fail")
	}

	// Cron workload cannot use relay ingress.
	cronProj := model.Project{
		Version:  1,
		Name:     "nightly",
		Kind:     model.CronKind,
		Image:    "ghcr.io/example/job:v1",
		Schedule: "0 2 * * *",
		Ingress:  &model.Ingress{Mode: "relay"},
	}
	if _, err := ValidateProject(cronProj); err == nil {
		t.Fatal("expected relay ingress on cron to fail")
	}

	// Schedule-only workflow (no api.route) cannot use relay ingress.
	scheduleOnlyWF := model.Project{
		Version:  2,
		Name:     "sync-wf",
		Kind:     model.WorkflowKind,
		Schedule: "0 * * * *",
		Source:   &model.Source{Workflow: &model.CronWorkflow{Package: "sync"}},
		Ingress:  &model.Ingress{Mode: "relay"},
	}
	if _, err := ValidateProject(scheduleOnlyWF); err == nil {
		t.Fatal("expected schedule-only workflow with relay ingress to fail")
	}

	// Routed workflow (with api.route) and v2 shorthand function support relay ingress.
	routedWF := scheduleOnlyWF
	routedWF.API = &model.WorkflowAPI{Route: "wf.apps.example.com", Auth: &model.WorkflowAPIAuth{Mode: "public"}}
	if gotWF, err := ValidateProject(routedWF); err != nil || !model.Relayed(gotWF) {
		t.Fatalf("expected routed workflow with relay ingress to succeed, got %v", err)
	}

	fnProj := model.Project{
		Version: 2,
		Name:    "hello-fn",
		Kind:    model.FunctionKind,
		Source:  &model.Source{Image: "ghcr.io/example/fn:v1"},
		Port:    8080,
		Route:   "fn.apps.example.com",
		Ingress: &model.Ingress{Mode: "relay"},
	}
	if gotFN, err := ValidateProject(fnProj); err != nil || !model.Relayed(gotFN) {
		t.Fatalf("expected v2 function with relay ingress to succeed, got %v", err)
	}
}

func TestValidateProjectOn(t *testing.T) {
	base := func(on string) model.Project {
		return model.Project{
			Version: 2,
			Name:    "shop",
			On:      on,
			Source:  &model.Source{Image: "ghcr.io/example/shop:v1"},
			Endpoint: &model.Endpoint{
				Exposure: "public",
				Port:     8080,
				Route:    "shop.apps.example.com",
			},
		}
	}

	got, err := ValidateProject(base(" mini-pc "))
	if err != nil || got.On != "mini-pc" {
		t.Fatalf("expected valid trimmed on, got %q err=%v", got.On, err)
	}
	got, err = ValidateProject(base("local"))
	if err != nil || got.On != "local" {
		t.Fatalf("expected valid on=local, got %q err=%v", got.On, err)
	}

	for _, bad := range []string{"MiniPC", "mini_pc", "mini pc", "mini/pc", "identity"} {
		if _, err := ValidateProject(base(bad)); err == nil {
			t.Fatalf("expected invalid on=%q to fail", bad)
		}
	}

	// Sidecars cannot declare their own target host.
	withSidecar := base("mini-pc")
	withSidecar.Sidecars = map[string]model.Project{
		"cache": {
			On:       "other-box",
			Source:   &model.Source{Image: "redis:7-alpine"},
			Endpoint: &model.Endpoint{Exposure: "loopback", Port: 6379},
			Health:   &model.Health{Exec: []string{"redis-cli", "ping"}},
		},
	}
	if _, err := ValidateProject(withSidecar); err == nil {
		t.Fatal("expected sidecar on override to fail")
	}

	// Memory workloads cannot declare on.
	mem := model.Project{
		Version: 3,
		Kind:    "memory",
		Name:    "files",
		On:      "mini-pc",
		Exports: map[string]model.MemoryExport{
			"data": {Path: "/srv/data", Protocols: []string{"webdav"}},
		},
	}
	if _, err := ValidateProject(mem); err == nil {
		t.Fatal("expected on on kind: memory to fail")
	}

	// ReadProjectTarget parses YAML, TOML, and JSON literal targets and ignores template expressions.
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, ".hostlier")
	if err := os.WriteFile(yamlPath, []byte("version: 2\nname: shop\non: mini-pc\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if name, on, err := ReadProjectTarget(yamlPath); err != nil || name != "shop" || on != "mini-pc" {
		t.Fatalf("YAML ReadProjectTarget got (%q, %q, %v)", name, on, err)
	}

	tomlPath := filepath.Join(dir, "hostlier.toml")
	if err := os.WriteFile(tomlPath, []byte("version = 2\nname = \"shop\"\non = \"home-lab\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if name, on, err := ReadProjectTarget(tomlPath); err != nil || name != "shop" || on != "home-lab" {
		t.Fatalf("TOML ReadProjectTarget got (%q, %q, %v)", name, on, err)
	}

	jsonPath := filepath.Join(dir, "hostlier.json")
	if err := os.WriteFile(jsonPath, []byte(`{"version":2,"name":"shop","on":"office-box"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if name, on, err := ReadProjectTarget(jsonPath); err != nil || name != "shop" || on != "office-box" {
		t.Fatalf("JSON ReadProjectTarget got (%q, %q, %v)", name, on, err)
	}

	tplPath := filepath.Join(dir, "templated.yaml")
	if err := os.WriteFile(tplPath, []byte("version: 2\nname: shop\non: ${{ var.host }}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if name, on, err := ReadProjectTarget(tplPath); err != nil || name != "shop" || on != "" {
		t.Fatalf("Templated ReadProjectTarget should skip expr, got (%q, %q, %v)", name, on, err)
	}
}
