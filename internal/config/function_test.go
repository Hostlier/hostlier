package config

import (
	"testing"

	"hostlier/internal/model"
)

// TestFunctionProjectDefaultsAndNormalization verifies canonical FaaS defaults and YAML decoding.
func TestFunctionProjectDefaultsAndNormalization(t *testing.T) {
	doc := []byte(`version: 2
kind: function
name: resize-image
source:
  image: ghcr.io/example/resize:v1
endpoint:
  exposure: public
  route: https://api.example.com/fn/resize
auth:
  mode: bearer
  secret: secret://fn-resize-token
schedule: "*/15 * * * *"
env:
  MAX_WIDTH: "1920"
secrets:
  S3_KEY: secret://assets-s3-key
`)
	input, err := DecodeProjectSources(doc, "")
	// Strict YAML decoding must accept every documented kind: function field.
	if err != nil {
		t.Fatal(err)
	}
	got, err := ValidateProject(input.Project)
	// Valid function manifests must normalize cleanly onto stateless HTTP defaults.
	if err != nil {
		t.Fatal(err)
	}
	// Verify normalized defaults, sleep lowering, auth secret and secret bindings.
	assertFunctionNormalizedDefaults(t, got)
}

// assertFunctionNormalizedDefaults checks port, idle timeout, health, schedule and auth bindings.
func assertFunctionNormalizedDefaults(t *testing.T, got model.Project) {
	t.Helper()
	// Verify default port, kind and canonical 5m scale-to-zero window.
	if got.Kind != model.FunctionKind || got.Port != 8080 || got.SleepAfter != "5m0s" || got.IdleTimeout != "5m0s" {
		t.Fatalf("unexpected defaults: %+v", got)
	}
	assertFunctionHealthAndAuth(t, got)
}

// assertFunctionHealthAndAuth checks health path, timeout, timezone and pinned auth bindings.
func assertFunctionHealthAndAuth(t *testing.T, got model.Project) {
	t.Helper()
	// Verify health path, timeout and schedule timezone defaults.
	if got.Health == nil || got.Health.Path != "/healthz" || got.TimeoutSeconds != 30 || got.TimeZone != "Etc/UTC" {
		t.Fatalf("unexpected health/schedule defaults: %+v", got)
	}
	bindings := model.SecretBindings(got)
	// Verify gateway auth secret participates in SecretBindings under auth/function.
	if got.Auth == nil || got.Auth.Secret != "fn-resize-token" || bindings[model.FunctionAuthSecretKey] != "fn-resize-token" {
		t.Fatalf("unexpected auth secret binding: auth=%+v bindings=%+v", got.Auth, bindings)
	}
}

// TestFunctionHMACAndBasePathHealth verifies HMAC defaults and prefixed health paths.
func TestFunctionHMACAndBasePathHealth(t *testing.T) {
	p := model.Project{
		Version:     2,
		Kind:        model.FunctionKind,
		Name:        "stripe-hook",
		Source:      &model.Source{Image: "ghcr.io/example/hook:v1"},
		Route:       "https://api.example.com/hooks/stripe",
		IdleTimeout: "2m",
		Auth:        &model.FunctionAuth{Mode: "hmac", Secret: "secret://stripe-whsec"},
		Env:         map[string]string{"FUNCTION_BASE_PATH": "/hooks/stripe"},
	}
	got, err := ValidateProject(p)
	// HMAC mode must default its header and prefix healthz from FUNCTION_BASE_PATH.
	if err != nil {
		t.Fatal(err)
	}
	// Check normalized HMAC header, idle timeout and prefixed health path.
	if got.Auth.Header != model.DefaultFunctionHMACHeader || got.SleepAfter != "2m0s" || got.Health.Path != "/hooks/stripe/healthz" {
		t.Fatalf("unexpected hmac normalization: %+v %+v", got.Auth, got.Health)
	}
}

// TestFunctionValidateInputSources verifies offline validation of zero-Dockerfile source.function entries.
func TestFunctionValidateInputSources(t *testing.T) {
	// All supported function runtimes must pass offline ValidateInput without Docker or Go builds.
	for _, src := range []model.FunctionSource{
		{Runtime: "go", Entry: "./cmd/resize", Architecture: "amd64"},
		{Runtime: "minion", Entry: "handler.ts", Architecture: "arm64"},
		{Runtime: "container", Entry: "ghcr.io/example/fn:v1"},
	} {
		p := model.Project{
			Version: 2,
			Kind:    model.FunctionKind,
			Name:    "fn-" + src.Runtime,
			Source:  &model.Source{Function: &src},
			Route:   "https://api.example.com/fn/" + src.Runtime,
		}
		// Offline structural validation must accept valid function sources.
		if err := ValidateInput(p); err != nil {
			t.Fatalf("runtime %s rejected: %v", src.Runtime, err)
		}
	}
	// Path traversal and unsupported runtimes must fail offline validation.
	for _, bad := range []model.FunctionSource{
		{Runtime: "python", Entry: "main.py"},
		{Runtime: "go", Entry: "../escape"},
		{Runtime: "minion", Entry: "/abs/handler.ts"},
		{Runtime: "go", Entry: "./cmd/fn", Architecture: "riscv64"},
	} {
		p := model.Project{
			Version: 2,
			Kind:    model.FunctionKind,
			Name:    "bad-fn",
			Source:  &model.Source{Function: &bad},
		}
		// Invalid function sources must never reach local packaging.
		if err := ValidateInput(p); err == nil {
			t.Fatalf("invalid source %+v accepted", bad)
		}
	}
}

// TestFunctionProjectRejectsInvalidConfigurations verifies schema and safety boundaries.
func TestFunctionProjectRejectsInvalidConfigurations(t *testing.T) {
	base := model.Project{
		Version: 2,
		Kind:    model.FunctionKind,
		Name:    "fn-ok",
		Source:  &model.Source{Image: "ghcr.io/example/fn:v1"},
		Route:   "https://api.example.com/fn/ok",
	}
	// Each mutation violates one FaaS safety or schema constraint.
	mutations := []func(*model.Project){
		// Functions require schema v2.
		func(p *model.Project) { p.Version = 1 },
		// Functions cannot attach persistent volumes.
		func(p *model.Project) { p.Volumes = map[string]model.Volume{"data": {Mount: "/data", Size: "1Gi"}} },
		// Functions cannot embed sidecars.
		func(p *model.Project) { p.Sidecars = map[string]model.Project{"s": {Workload: "worker"}} },
		// Functions scale via idleTimeout, not explicit replica count 2.
		func(p *model.Project) { two := 2; p.Replicas = &two },
		// Bearer auth requires a secret reference.
		func(p *model.Project) { p.Auth = &model.FunctionAuth{Mode: "bearer"} },
		// Public auth forbids unused secret references.
		func(p *model.Project) { p.Auth = &model.FunctionAuth{Mode: "public", Secret: "tok"} },
		// Unknown auth modes must fail closed.
		func(p *model.Project) { p.Auth = &model.FunctionAuth{Mode: "basic", Secret: "tok"} },
		// Timeout bounds reject excessive values.
		func(p *model.Project) { p.TimeoutSeconds = 999 },
		// Timezone requires an accompanying schedule.
		func(p *model.Project) { p.TimeZone = "Europe/London" },
		// Conflicting idleTimeout and sleepAfter must fail validation.
		func(p *model.Project) { p.IdleTimeout = "5m"; p.SleepAfter = "10m" },
	}
	// Every invalid mutation must be rejected by ValidateProject.
	for i, mutate := range mutations {
		candidate := base
		mutate(&candidate)
		// Reject invalid function specs deterministically.
		if _, err := ValidateProject(candidate); err == nil {
			t.Fatalf("case %d unexpectedly accepted: %+v", i, candidate)
		}
	}
	svc := model.Project{Version: 2, Name: "web", Source: &model.Source{Image: "nginx"}, Endpoint: &model.Endpoint{Exposure: "public", Port: 80}, Auth: &model.FunctionAuth{Mode: "public"}}
	// Ordinary services cannot declare function-only auth or idleTimeout fields.
	if _, err := ValidateProject(svc); err == nil {
		t.Fatal("function auth accepted on ordinary service")
	}
}
