package config

import (
	"testing"

	"hostlier/internal/model"
)

// TestValidateWorkflowAppProject verifies consolidated kind: workflow manifests with API and schedule.
func TestValidateWorkflowAppProject(t *testing.T) {
	p := model.Project{
		Version:  2,
		Kind:     model.WorkflowKind,
		Name:     "order-flow",
		Schedule: "0 * * * *",
		TimeZone: "Europe/London",
		Source: &model.Source{
			Workflow: &model.CronWorkflow{Package: "order-flow", TimeoutSeconds: 600},
		},
		API: &model.WorkflowAPI{
			Route:           "api.example.com/workflows/orders/",
			Auth:            &model.WorkflowAPIAuth{Mode: "hmac", Secret: "secret://orders-hmac"},
			SyncWaitSeconds: 20,
			AllowSignals:    true,
		},
	}
	got, err := ValidateProject(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.Route != "https://api.example.com/workflows/orders" || got.API.Route != got.Route {
		t.Fatalf("unexpected route normalization: route=%q api=%+v", got.Route, got.API)
	}
	if got.API.Auth.Header != model.DefaultFunctionHMACHeader || got.API.Auth.Secret != "orders-hmac" || got.Secrets["WORKFLOW_API_SECRET"] != "orders-hmac" {
		t.Fatalf("unexpected api auth normalization: auth=%+v secrets=%+v", got.API.Auth, got.Secrets)
	}
}

// TestValidateWorkflowAppRejectsInvalidFields rejects unsupported service fields and bad API auth.
func TestValidateWorkflowAppRejectsInvalidFields(t *testing.T) {
	base := func() model.Project {
		return model.Project{
			Version: 2,
			Kind:    model.WorkflowKind,
			Name:    "order-flow",
			Source:  &model.Source{Workflow: &model.CronWorkflow{Package: "order-flow"}},
		}
	}
	cases := map[string]func(*model.Project){
		"missing workflow": func(p *model.Project) { p.Source = nil },
		"bad sync wait":    func(p *model.Project) { p.API = &model.WorkflowAPI{Route: "api.example.com/wf", SyncWaitSeconds: 90} },
		"bearer no secret": func(p *model.Project) { p.API = &model.WorkflowAPI{Route: "api.example.com/wf", Auth: &model.WorkflowAPIAuth{Mode: "bearer"}} },
		"bearer header": func(p *model.Project) {
			p.API = &model.WorkflowAPI{Route: "api.example.com/wf", Auth: &model.WorkflowAPIAuth{Mode: "bearer", Secret: "tok", Header: "X-Custom"}}
		},
		"unknown mode": func(p *model.Project) {
			p.API = &model.WorkflowAPI{Route: "api.example.com/wf", Auth: &model.WorkflowAPIAuth{Mode: "magic"}}
		},
		"stray timezone": func(p *model.Project) { p.TimeZone = "UTC" },
		"container field": func(p *model.Project) { p.Image = "nginx:1.28" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			p := base()
			mutate(&p)
			if _, err := ValidateProject(p); err == nil {
				t.Fatalf("expected error for %s", name)
			}
		})
	}
}
