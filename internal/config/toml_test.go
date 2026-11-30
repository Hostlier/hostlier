package config

import (
	"os"
	"path/filepath"
	"testing"
)

// TestReadTOMLServiceAndCrons verifies dotted-key TOML decoding for services and all cron targets.
func TestReadTOMLServiceAndCrons(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hostlier.toml")
	content := `
version = 2
name = "analytics"
source.image = "ghcr.io/acme/analytics:1.0"
endpoint.exposure = "public"
endpoint.port = 3000
endpoint.route = "https://analytics.apps.example.com"
resources.cpu = "0.5"
resources.memory = "256Mi"

[env]
NODE_ENV = "production"

[secrets]
API_TOKEN = "secret://billing-api-token"

[cron.daily-report]
schedule = "0 7 * * 1-5"
timeZone = "Europe/London"
command = ["/app/analytics", "report"]

[cron.ping-webhook]
schedule = "*/5 * * * *"
http.method = "POST"
http.url = "https://api.example.com/sync"
http.headers.Authorization = "Bearer ${API_TOKEN}"
http.body = '{"source":"cron"}'

[cron.billing-sync]
schedule = "0 * * * *"
workflow.package = "billing-sync"
workflow.input.mode = "incremental"
workflow.timeoutSeconds = 900
`
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := ReadProject(path)
	if err != nil {
		t.Fatalf("ReadProject(hostlier.toml) failed: %v", err)
	}
	if p.Name != "analytics" || p.Port != 3000 || p.Image != "ghcr.io/acme/analytics:1.0" {
		t.Fatalf("unexpected decoded TOML service: %+v", p)
	}
	if p.Cron["daily-report"].Command[0] != "/app/analytics" {
		t.Fatalf("unexpected container cron: %+v", p.Cron["daily-report"])
	}
	if p.Cron["ping-webhook"].HTTP == nil || p.Cron["ping-webhook"].HTTP.Method != "POST" {
		t.Fatalf("unexpected HTTP cron: %+v", p.Cron["ping-webhook"])
	}
	if p.Cron["billing-sync"].Workflow == nil || p.Cron["billing-sync"].Workflow.Package != "billing-sync" {
		t.Fatalf("unexpected workflow cron: %+v", p.Cron["billing-sync"])
	}
}

// TestReadTOMLRejectsUnknownFieldsAndMalformedSyntax checks strict KnownFields enforcement for TOML.
func TestReadTOMLRejectsUnknownFieldsAndMalformedSyntax(t *testing.T) {
	dir := t.TempDir()
	unknown := filepath.Join(dir, "unknown.toml")
	if err := os.WriteFile(unknown, []byte("version = 2\nname = \"demo\"\nnotAField = true\nsource.image = \"example/app:1\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadProject(unknown); err == nil {
		t.Fatal("expected unknown TOML field to fail")
	}

	malformed := filepath.Join(dir, "bad.toml")
	if err := os.WriteFile(malformed, []byte("version = [unterminated\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadProject(malformed); err == nil {
		t.Fatal("expected malformed TOML to fail")
	}
}

// TestReadTOMLStandaloneHTTPCronAndVars checks standalone TOML cron with deploy-time variable expansion.
func TestReadTOMLStandaloneHTTPCronAndVars(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sync.toml")
	content := `
version = 2
kind = "cron"
name = "ping-api"
schedule = "0 * * * *"
http.method = "POST"
http.url = "https://${{ var.API_HOST }}/sync"
http.timeoutSeconds = 30
`
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	input, err := ReadProjectSourcesWithVars(path, "", VariableOptions{
		LookupVar: func(name string, _ VarSpec) (VarValue, bool, error) {
			if name == "API_HOST" {
				return VarValue{String: "api.example.com"}, true, nil
			}
			return VarValue{}, false, nil
		},
	})
	if err != nil {
		t.Fatalf("ReadProjectSourcesWithVars(.toml) failed: %v", err)
	}
	p, err := ValidateProject(input.Project)
	if err != nil {
		t.Fatalf("ValidateProject failed: %v", err)
	}
	if p.HTTP == nil || p.HTTP.URL != "https://api.example.com/sync" {
		t.Fatalf("unexpected expanded TOML HTTP cron: %+v", p.HTTP)
	}
}
