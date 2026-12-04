package config

import (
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
