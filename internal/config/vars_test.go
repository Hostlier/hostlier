package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestExpandVariablesAcrossAllFieldTypes verifies string and non-string coercion across model.Project fields.
func TestExpandVariablesAcrossAllFieldTypes(t *testing.T) {
	doc := `
version: ${{ var.SCHEMA_VERSION }}
name: ${{ var.APP_NAME }}
replicas: ${{ var.REPLICAS }}
source:
  image: ghcr.io/acme/${{ var.APP_NAME }}:${{ var.TAG }}
endpoint:
  exposure: public
  port: ${{ var.PORT }}
  route: https://${{ var.SUBDOMAIN }}.${{ hostlier.domain }}/${{ var.PATH_PREFIX }}
  streaming: ${{ var.STREAMING }}
proxy:
  stripPrefix: ${{ var.STRIP_PREFIX }}
health:
  path: /health
  timeoutSeconds: ${{ var.HEALTH_TIMEOUT }}
command: ${{ var.COMMAND }}
args:
  - --workers
  - ${{ var.WORKERS }}
resources: ${{ var.RESOURCES }}
configs:
  app:
    mount: /etc/app/config.toml
    mode: ${{ var.CONFIG_MODE }}
    content: |
      host = "${{ hostlier.domain }}"
      literal = "$${{ var.NOT_EXPANDED }}"
env:
  ${{ var.DYNAMIC_ENV_KEY }}: ${{ var.PIN_CODE }}
  APP_PORT: ${{ var.PORT }}
  DEBUG: ${{ var.STRIP_PREFIX }}
  SHA: ${{ git.short_sha }}
sidecars:
  worker:
    workload: worker
    source:
      image: ghcr.io/acme/worker:${{ var.TAG }}
    health:
      exec: ${{ var.WORKER_HEALTH }}
    required: ${{ var.WORKER_REQUIRED }}
    shutdown:
      graceSeconds: ${{ var.GRACE_SECONDS }}
`
	values := map[string]VarValue{
		"SCHEMA_VERSION":  {String: "2"},
		"APP_NAME":        {String: "billing"},
		"REPLICAS":        {String: "0"},
		"TAG":             {String: "v1.4.2"},
		"PORT":            {String: "8080"},
		"SUBDOMAIN":       {String: "pay"},
		"PATH_PREFIX":     {String: "api"},
		"STREAMING":       {String: "true"},
		"STRIP_PREFIX":    {String: "true"},
		"HEALTH_TIMEOUT":  {String: "15"},
		"COMMAND":         {String: `["/app/server", "--serve"]`},
		"WORKERS":         {String: "4"},
		"RESOURCES":       {String: `{cpu: "0.5", memory: "256Mi"}`},
		"CONFIG_MODE":     {String: "0444"},
		"DYNAMIC_ENV_KEY": {String: "ACCESS_PIN"},
		"PIN_CODE":        {String: "007"},
		"WORKER_HEALTH":   {String: `["/bin/true"]`},
		"WORKER_REQUIRED": {String: "false"},
		"GRACE_SECONDS":   {String: "30"},
	}
	builtins := map[string]VarValue{
		"hostlier.domain": {String: "apps.example.com"},
		"git.short_sha":   {String: "1234567"},
	}
	input, err := DecodeProjectSourcesWithVars([]byte(doc), "", VariableOptions{
		LookupVar: func(name string, _ VarSpec) (VarValue, bool, error) {
			v, ok := values[name]
			return v, ok, nil
		},
		LookupBuiltin: func(ns, key string) (VarValue, error) {
			return builtins[ns+"."+key], nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := ValidateProject(input.Project)
	if err != nil {
		t.Fatal(err)
	}
	if p.Version != 2 || p.Name != "billing" || p.Port != 8080 || p.Replicas == nil || *p.Replicas != 0 {
		t.Fatalf("unexpected identity/capacity: %+v", p)
	}
	if p.Route != "pay.apps.example.com/api" || p.Proxy == nil || !p.Proxy.StripPrefix {
		t.Fatalf("unexpected route/proxy: route=%q proxy=%+v", p.Route, p.Proxy)
	}
	if p.Endpoint == nil || p.Endpoint.Streaming == nil || !*p.Endpoint.Streaming {
		t.Fatalf("unexpected endpoint streaming: %+v", p.Endpoint)
	}
	if p.Health == nil || p.Health.TimeoutSeconds != 15 {
		t.Fatalf("unexpected health: %+v", p.Health)
	}
	if len(p.Command) != 2 || p.Command[0] != "/app/server" || p.Command[1] != "--serve" {
		t.Fatalf("unexpected command: %#v", p.Command)
	}
	if len(p.Args) != 2 || p.Args[1] != "4" {
		t.Fatalf("unexpected args: %#v", p.Args)
	}
	if p.Resources == nil || p.Resources.CPU != "0.5" || p.Resources.Memory != "256Mi" {
		t.Fatalf("unexpected resources: %+v", p.Resources)
	}
	if p.Configs["app"].Mode != 0444 {
		t.Fatalf("unexpected config mode: %#o", p.Configs["app"].Mode)
	}
	if !strings.Contains(p.Configs["app"].Content, `host = "apps.example.com"`) || !strings.Contains(p.Configs["app"].Content, `literal = "${{ var.NOT_EXPANDED }}"`) {
		t.Fatalf("unexpected config content: %q", p.Configs["app"].Content)
	}
	// String fields must preserve leading zeros and all-numeric values without type mangling.
	if p.Env["ACCESS_PIN"] != "007" || p.Env["APP_PORT"] != "8080" || p.Env["DEBUG"] != "true" || p.Env["SHA"] != "1234567" {
		t.Fatalf("unexpected env: %#v", p.Env)
	}
	worker := p.Sidecars["worker"]
	if worker.Required == nil || *worker.Required || worker.Shutdown == nil || worker.Shutdown.GraceSeconds != 30 || worker.Source == nil || worker.Source.Image != "ghcr.io/acme/worker:v1.4.2" {
		t.Fatalf("unexpected sidecar: %+v", worker)
	}
}

// TestVarsBlockDefaultsTypesAndOverrides verifies optional vars declarations, shorthand defaults, and chained defaults.
func TestVarsBlockDefaultsTypesAndOverrides(t *testing.T) {
	doc := `
version: 2
name: ${{ var.APP }}
vars:
  APP: demo
  PORT:
    type: int
    default: 8080
  TAG:
    default: ${{ git.short_sha }}
  ROUTE:
    default: https://${{ var.APP }}.${{ hostlier.domain }}
  STRIP:
    type: bool
    default: false
source:
  image: nginx:${{ var.TAG }}
endpoint:
  exposure: public
  port: ${{ var.PORT }}
  route: ${{ var.ROUTE }}
proxy:
  stripPrefix: ${{ var.STRIP }}
`
	builtins := map[string]VarValue{
		"git.short_sha":   {String: "abc1234"},
		"hostlier.domain": {String: "apps.example.com"},
	}
	// Defaults resolve cleanly without overrides.
	input, err := DecodeProjectSourcesWithVars([]byte(doc), "", VariableOptions{
		LookupBuiltin: func(ns, key string) (VarValue, error) {
			return builtins[ns+"."+key], nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := ValidateProject(input.Project)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "demo" || p.Port != 8080 || p.Image != "nginx:abc1234" || p.Route != "demo.apps.example.com" || p.Proxy.StripPrefix {
		t.Fatalf("unexpected defaulted project: %+v", p)
	}
	// Explicit deploy-time override beats declared defaults.
	input, err = DecodeProjectSourcesWithVars([]byte(doc), "", VariableOptions{
		LookupVar: func(name string, _ VarSpec) (VarValue, bool, error) {
			switch name {
			case "APP":
				return VarValue{String: "staging"}, true, nil
			case "PORT":
				return VarValue{String: "9090"}, true, nil
			}
			return VarValue{}, false, nil
		},
		LookupBuiltin: func(ns, key string) (VarValue, error) {
			return builtins[ns+"."+key], nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err = ValidateProject(input.Project)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "staging" || p.Port != 9090 || p.Route != "staging.apps.example.com" {
		t.Fatalf("unexpected overridden project: %+v", p)
	}
}

// TestSecretVariablesStayPrivate verifies secret placement, $-escaping, dynamic secret namespaces, and hidden prompts.
func TestSecretVariablesStayPrivate(t *testing.T) {
	doc := `
version: 2
name: app-${{ var.ENV }}
vars:
  ENV:
    default: prod
  API_KEY:
    secret: true
    default: ${{ env.RAW_KEY }}
  STORED_NAME:
    default: shared-db
source:
  image: nginx:1.28-alpine
endpoint:
  exposure: public
  port: 80
  route: https://app-${{ var.ENV }}.example.com
secrets:
  API_KEY: ${{ var.API_KEY }}
  ADHOC_SECRET: ${{ var.ADHOC_PASS }}
  EXISTING: secret://${{ var.STORED_NAME }}
`
	promptSensitivity := map[string]bool{}
	input, err := DecodeProjectSourcesWithVars([]byte(doc), "", VariableOptions{
		LookupBuiltin: func(ns, key string) (VarValue, error) {
			if ns == "env" && key == "RAW_KEY" {
				return VarValue{String: "$2a$10$secret-hash"}, nil
			}
			return VarValue{}, invalid("unexpected builtin")
		},
		PromptVar: func(name string, _ VarSpec, sensitive bool) (VarValue, bool, error) {
			promptSensitivity[name] = sensitive
			return VarValue{String: "$prompted-secret"}, true, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !promptSensitivity["ADHOC_PASS"] {
		t.Fatal("ad-hoc secret-only variable should prompt as sensitive")
	}
	if len(input.Secrets) != 2 {
		t.Fatalf("expected 2 local secrets, got %d", len(input.Secrets))
	}
	// Leading $ from expanded values must be preserved literally without double-escaping.
	if *input.Secrets[0].Value != "$2a$10$secret-hash" || *input.Secrets[1].Value != "$prompted-secret" {
		t.Fatalf("secret bytes corrupted: %q %q", *input.Secrets[0].Value, *input.Secrets[1].Value)
	}
	if input.Project.Secrets["EXISTING"] != "shared-db" {
		t.Fatalf("unexpected stored secret ref: %q", input.Project.Secrets["EXISTING"])
	}
	if !strings.HasPrefix(input.Project.Secrets["API_KEY"], "hl-app-prod-") {
		t.Fatalf("secret namespace did not use resolved app name: %q", input.Project.Secrets["API_KEY"])
	}
	wire, _ := json.Marshal(input)
	for _, secret := range []string{"secret-hash", "prompted-secret"} {
		if strings.Contains(string(wire), secret) {
			t.Fatalf("secret leaked into serialized ProjectInput: %s", wire)
		}
	}
}

// TestSecretVariableRejectedOutsideSecrets enforces Hostlier's plaintext-plan boundary.
func TestSecretVariableRejectedOutsideSecrets(t *testing.T) {
	doc := `
version: 2
name: demo
vars:
  TOKEN:
    secret: true
source:
  image: nginx:1.28-alpine
endpoint:
  exposure: public
  port: 80
  route: https://demo.example.com
env:
  LEAKED: ${{ var.TOKEN }}
`
	_, err := DecodeProjectSourcesWithVars([]byte(doc), "", VariableOptions{
		LookupVar: func(name string, _ VarSpec) (VarValue, bool, error) {
			return VarValue{String: "top-secret-value"}, true, nil
		},
	})
	if err == nil || strings.Contains(err.Error(), "top-secret-value") {
		t.Fatalf("expected safe rejection for secret variable outside secrets, got %v", err)
	}
}

// TestNoSecondOrderTemplateInjection ensures user-supplied values containing ${{ ... }} are never re-evaluated.
func TestNoSecondOrderTemplateInjection(t *testing.T) {
	doc := `
version: 2
name: demo
source:
  image: nginx:1.28-alpine
endpoint:
  exposure: public
  port: 80
  route: https://demo.example.com
env:
  GREETING: ${{ var.MSG }}
`
	builtinCalls := 0
	input, err := DecodeProjectSourcesWithVars([]byte(doc), "", VariableOptions{
		LookupVar: func(name string, _ VarSpec) (VarValue, bool, error) {
			return VarValue{String: "literal ${{ env.SHOULD_NOT_RUN }}"}, true, nil
		},
		LookupBuiltin: func(ns, key string) (VarValue, error) {
			builtinCalls++
			return VarValue{String: "LEAKED"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if builtinCalls != 0 || input.Project.Env["GREETING"] != "literal ${{ env.SHOULD_NOT_RUN }}" {
		t.Fatalf("second-order template injection occurred: calls=%d val=%q", builtinCalls, input.Project.Env["GREETING"])
	}
}

// TestVariableValidationErrors covers cycles, bad types, unclosed syntax, unknown namespaces, and required conflicts.
func TestVariableValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		doc  string
		vars map[string]VarValue
	}{
		{
			name: "circular defaults",
			doc:  "version: 2\nname: ${{ var.A }}\nvars:\n  A: ${{ var.B }}\n  B: ${{ var.A }}\n",
		},
		{
			name: "required and default conflict",
			doc:  "version: 2\nname: demo\nvars:\n  TAG:\n    required: true\n    default: latest\n",
		},
		{
			name: "unknown vars field",
			doc:  "version: 2\nname: demo\nvars:\n  TAG:\n    defualt: latest\n",
		},
		{
			name: "invalid int coercion",
			doc:  "version: 2\nname: demo\nport: ${{ var.PORT }}\n",
			vars: map[string]VarValue{"PORT": {String: "not-a-port"}},
		},
		{
			name: "invalid bool coercion",
			doc:  "version: 2\nname: demo\nproxy:\n  stripPrefix: ${{ var.STRIP }}\n",
			vars: map[string]VarValue{"STRIP": {String: "maybe"}},
		},
		{
			name: "unclosed expression",
			doc:  "version: 2\nname: ${{ var.APP\n",
		},
		{
			name: "unknown namespace",
			doc:  "version: 2\nname: ${{ magic.APP }}\n",
		},
		{
			name: "unknown hostlier builtin",
			doc:  "version: 2\nname: ${{ hostlier.unknown }}\n",
		},
		{
			name: "missing required var",
			doc:  "version: 2\nname: demo\nvars:\n  NEEDED:\n    required: true\n",
		},
		{
			name: "list in string interpolation",
			doc:  "version: 2\nname: app-${{ var.ITEMS }}\n",
			vars: map[string]VarValue{"ITEMS": {Node: mustYAMLNode(t, "[a, b]")}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeProjectSourcesWithVars([]byte(tc.doc), "", VariableOptions{
				LookupVar: func(name string, _ VarSpec) (VarValue, bool, error) {
					v, ok := tc.vars[name]
					return v, ok, nil
				},
			})
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

// TestParseVarFiles verifies both structured YAML and .env variable files.
func TestParseVarFiles(t *testing.T) {
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "prod.yaml")
	if err := os.WriteFile(yamlPath, []byte("PORT: 8080\nSTRIP: true\nCMD: [/app/run, --fast]\nTAG: v2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	yamlVars, err := ParseVarFile(yamlPath)
	if err != nil {
		t.Fatal(err)
	}
	if yamlVars["PORT"].Node.Tag != "!!int" || yamlVars["STRIP"].Node.Tag != "!!bool" || yamlVars["CMD"].Node.Kind != yaml.SequenceNode {
		t.Fatalf("YAML var types lost: %+v", yamlVars)
	}

	envPath := filepath.Join(dir, ".env.prod")
	envContent := "# comment\nexport TAG=v3\nDSN=\"postgres://u:p@h/db?sslmode=require\"\nRAW='literal $VAL'\nEMPTY=\n"
	if err := os.WriteFile(envPath, []byte(envContent), 0600); err != nil {
		t.Fatal(err)
	}
	envVars, err := ParseVarFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if envVars["TAG"].String != "v3" || envVars["DSN"].String != "postgres://u:p@h/db?sslmode=require" || envVars["RAW"].String != "literal $VAL" || envVars["EMPTY"].String != "" {
		t.Fatalf("unexpected .env vars: %+v", envVars)
	}
}

func mustYAMLNode(t *testing.T, raw string) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Content[0]
}
