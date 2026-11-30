package config

import (
	"testing"

	"hostlier/internal/model"
)

func parseWorkflowCronTest(data []byte) (model.Project, error) {
	var p model.Project
	if err := DecodeYAML(data, &p); err != nil {
		return p, err
	}
	return ValidateProject(p)
}

func TestWorkflowCronConfigValidation(t *testing.T) {
	validStandalone := []byte(`
version: 2
kind: cron
name: api-sync
schedule: "0 * * * *"
source:
  workflow:
    package: billing-sync
    input:
      mode: incremental
    timeoutSeconds: 600
resources:
  cpu: "0.5"
  memory: 256Mi
`)
	p, err := parseWorkflowCronTest(validStandalone)
	if err != nil {
		t.Fatalf("valid standalone workflow cron rejected: %v", err)
	}
	if p.TimeZone != "Etc/UTC" || p.Source == nil || p.Source.Workflow == nil || p.Source.Workflow.Package != "billing-sync" {
		t.Fatalf("unexpected normalized workflow cron: %+v", p)
	}

	// Reject mixing workflow source with container command.
	badMixed := []byte(`
version: 2
kind: cron
name: api-sync
schedule: "@hourly"
source:
  workflow:
    package: billing-sync
command: ["/bin/true"]
`)
	if _, err := parseWorkflowCronTest(badMixed); err == nil {
		t.Fatal("expected mixed workflow and command to fail")
	}

	// Service with workflow-backed cron job.
	validService := []byte(`
version: 2
name: analytics
source:
  image: example/analytics:1
endpoint:
  exposure: public
  port: 8080
  route: analytics.apps.example.com
cron:
  sync:
    schedule: "*/30 * * * *"
    workflow:
      package: billing-sync
      input:
        full: false
`)
	svc, err := parseWorkflowCronTest(validService)
	if err != nil {
		t.Fatalf("valid service workflow cron rejected: %v", err)
	}
	if svc.Cron["sync"].Workflow == nil || svc.Cron["sync"].Workflow.Package != "billing-sync" {
		t.Fatalf("unexpected service workflow cron: %+v", svc.Cron["sync"])
	}

	// Reject service cron with both workflow and command.
	badService := []byte(`
version: 1
name: analytics
image: example/analytics:1
port: 8080
cron:
  sync:
    schedule: "@daily"
    command: ["/app/run"]
    workflow:
      package: billing-sync
`)
	if _, err := parseWorkflowCronTest(badService); err == nil {
		t.Fatal("expected service cron with both workflow and command to fail")
	}
	if !model.HasWorkflowCron(svc) || model.HasContainerServiceCron(svc) {
		t.Fatal("unexpected workflow/container cron helper results")
	}

	// Standalone HTTP cron (no image, no Go workflow package required).
	validHTTP := []byte(`
version: 2
kind: cron
name: webhook-ping
schedule: "*/5 * * * *"
http:
  method: post
  url: https://api.example.com/hook
  headers:
    Authorization: "Bearer ${API_TOKEN}"
  body: '{"ping":true}'
  timeoutSeconds: 20
secrets:
  API_TOKEN: hook-token
`)
	hp, err := parseWorkflowCronTest(validHTTP)
	if err != nil {
		t.Fatalf("valid HTTP cron rejected: %v", err)
	}
	if hp.HTTP == nil || hp.HTTP.Method != "POST" || hp.HTTP.URL != "https://api.example.com/hook" {
		t.Fatalf("unexpected HTTP cron: %+v", hp.HTTP)
	}
	badHTTP := []byte(`
version: 2
kind: cron
name: bad-ping
schedule: "@hourly"
http:
  method: GET
  url: https://api.example.com/hook
  body: "not-allowed-on-get"
`)
	if _, err := parseWorkflowCronTest(badHTTP); err == nil {
		t.Fatal("expected GET HTTP cron with body to fail")
	}
}
