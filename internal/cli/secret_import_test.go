package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecretImportEnvFileToSwarmAndDryRun(t *testing.T) {
	dir := t.TempDir()
	envContent := `
# Production credentials
export DATABASE_URL="postgres://user:pass@db.example.com/app"
STRIPE_API_KEY='sk_live_12345'
EMPTY_PLACEHOLDER=
`
	if err := os.WriteFile(filepath.Join(dir, ".env.prod"), []byte(envContent), 0600); err != nil {
		t.Fatal(err)
	}

	// 1. Offline --dry-run works without a controller connection and never leaks plaintext values.
	var out, errOut bytes.Buffer
	err := RunWithOptions(
		context.Background(),
		[]string{"secret", "import", ".env.prod", "--swarm", "billing", "--dry-run", "--json"},
		strings.NewReader(""), &out, &errOut,
		Options{Home: t.TempDir(), CWD: dir},
	)
	if err != nil {
		t.Fatalf("secret import --dry-run failed: %v %s", err, errOut.String())
	}
	if strings.Contains(out.String(), "sk_live_12345") || strings.Contains(out.String(), "postgres://") {
		t.Fatalf("dry-run leaked secret value: %s", out.String())
	}
	var preview map[string]any
	if err := json.Unmarshal(out.Bytes(), &preview); err != nil {
		t.Fatalf("invalid dry-run JSON: %v %s", err, out.String())
	}
	bindings := preview["bindings"].(map[string]any)
	if bindings["DATABASE_URL"] != "secret://billing-database-url" || bindings["STRIPE_API_KEY"] != "secret://billing-stripe-api-key" {
		t.Fatalf("unexpected bindings: %+v", bindings)
	}
	skipped := preview["skipped"].([]any)
	if len(skipped) != 1 || skipped[0] != "EMPTY_PLACEHOLDER" {
		t.Fatalf("expected EMPTY_PLACEHOLDER skipped, got %+v", skipped)
	}

	// 2. Live upload sends each non-empty entry scoped to the target swarm.
	uploaded := map[string]map[string]any{}
	f := &fakeClient{reply: func(c call) (any, error) {
		if c.method == "PUT" && strings.HasPrefix(c.path, "/v1/secrets/") {
			name := strings.TrimPrefix(c.path, "/v1/secrets/")
			body := c.body.(map[string]any)
			uploaded[name] = body
			return map[string]string{"name": name, "revision": "rev-" + name, "swarm": body["swarm"].(string)}, nil
		}
		t.Fatalf("unexpected request: %+v", c)
		return nil, nil
	}}
	out.Reset()
	errOut.Reset()
	err = RunWithOptions(
		context.Background(),
		[]string{"secret", "import", "--file", ".env.prod", "--swarm", "billing", "--json"},
		strings.NewReader(""), &out, &errOut,
		Options{Home: t.TempDir(), CWD: dir, Client: f},
	)
	if err != nil {
		t.Fatalf("secret import failed: %v %s", err, errOut.String())
	}
	if strings.Contains(out.String(), "sk_live_12345") || strings.Contains(out.String(), "postgres://") {
		t.Fatalf("import output leaked secret value: %s", out.String())
	}
	if len(uploaded) != 2 {
		t.Fatalf("expected 2 uploaded secrets, got %+v", uploaded)
	}
	if uploaded["billing-database-url"]["swarm"] != "billing" || uploaded["billing-database-url"]["value"] != "postgres://user:pass@db.example.com/app" {
		t.Fatalf("unexpected database-url upload: %+v", uploaded["billing-database-url"])
	}
	if uploaded["billing-stripe-api-key"]["swarm"] != "billing" || uploaded["billing-stripe-api-key"]["value"] != "sk_live_12345" {
		t.Fatalf("unexpected stripe-api-key upload: %+v", uploaded["billing-stripe-api-key"])
	}

	// 3. Reject conflicting --swarm and --app flags.
	if _, err := invoke([]string{"secret", "import", ".env.prod", "--swarm", "billing", "--app", "api"}, "", Options{CWD: dir, Client: f}); err == nil {
		t.Fatal("expected --swarm and --app together to fail")
	}

	// 4. secret list --swarm queries the filtered endpoint.
	var listPath string
	listClient := &fakeClient{reply: func(c call) (any, error) {
		listPath = c.path
		return map[string]any{"secrets": []any{}}, nil
	}}
	if _, err := invoke([]string{"secret", "list", "--swarm", "billing"}, "", Options{Client: listClient}); err != nil {
		t.Fatalf("secret list --swarm failed: %v", err)
	}
	if listPath != "/v1/secrets?swarm=billing" {
		t.Fatalf("expected /v1/secrets?swarm=billing, got %q", listPath)
	}
}
