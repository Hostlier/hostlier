package cloudsdk

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type varMockRunner struct {
	domains     []string
	domainCalls int
	specs       map[string]map[string]any
}

func (r *varMockRunner) Run(_ context.Context, args []string, _ string) (Result, error) {
	if len(args) == 0 {
		return Result{}, nil
	}
	switch args[0] {
	case "validate":
		return Result{Stdout: `{"valid":true}`}, nil
	case "domains":
		r.domainCalls++
		data, _ := json.Marshal(map[string]any{"domains": r.domains})
		return Result{Stdout: string(data)}, nil
	case "deploy", "update":
		file, _ := sdkArgument(args, "--file")
		raw, err := os.ReadFile(file)
		if err != nil {
			return Result{}, err
		}
		var spec map[string]any
		if err := yaml.Unmarshal(raw, &spec); err != nil {
			return Result{}, err
		}
		if src, ok := spec["source"].(map[string]any); ok {
			spec["image"] = src["image"]
		}
		name, _ := spec["name"].(string)
		r.specs[name] = spec
		return Result{Stdout: `{"operationId":"op-1"}`}, nil
	case "status":
		name := args[1]
		spec := r.specs[name]
		route, _ := spec["route"].(string)
		payload := map[string]any{
			"name":          name,
			"status":        "running",
			"url":           "https://" + route,
			"spec":          spec,
			"runtimeStatus": map[string]any{"running": true, "readyReplicas": 1},
		}
		data, _ := json.Marshal(payload)
		return Result{Stdout: string(data)}, nil
	default:
		return Result{Stdout: `{}`}, nil
	}
}

func TestGoSDKDeployTimeAndMagicVariables(t *testing.T) {
	dir := t.TempDir()
	digest := "ghcr.io/acme/demo@sha256:" + strings.Repeat("a", 64)
	bundlePath := filepath.Join(dir, "bundle.hostlier")
	bundle := `
version: 2
name: ${{ var.APP }}
replicas: ${{ var.REPLICAS }}
swarm: ${{ hostlier.swarm }}
vars:
  APP: placeholder
  TAG:
    default: v1
  PORT:
    type: int
    default: 8080
  SECRET_REF:
    secret: true
source:
  image: ` + digest + `
endpoint:
  exposure: public
  port: ${{ var.PORT }}
  route: https://${{ var.SUBDOMAIN }}.${{ hostlier.domain }}/app
proxy:
  stripPrefix: ${{ var.STRIP }}
command: ${{ var.CMD }}
resources: ${{ var.RESOURCES }}
configs:
  app:
    mount: /etc/app/config.txt
    mode: ${{ var.MODE }}
    content: "host=${{ hostlier.domain }} literal=$${{ var.RAW }} date=${{ time.date }}"
env:
  PIN: ${{ var.PIN }}
  APP_PORT: ${{ var.PORT }}
  TAG: ${{ var.TAG }}
  SERVER: ${{ hostlier.server }}
  HOST: ${{ hostlier.host }}
  ARCH: ${{ hostlier.architecture }}
  INJECTED: ${{ var.LITERAL_EXPR }}
secrets:
  API_KEY: secret://${{ var.SECRET_REF }}
`
	if err := os.WriteFile(bundlePath, []byte(bundle), 0600); err != nil {
		t.Fatal(err)
	}
	runner := &varMockRunner{
		domains: []string{"cloud.example.com"},
		specs:   map[string]map[string]any{},
	}
	client, err := Open(Options{
		BundlePath:     bundlePath,
		StateDirectory: filepath.Join(dir, "state"),
		Server:         "prod",
		Swarm:          "core",
		Architecture:   "arm64",
		Vars:           map[string]any{"TAG": "v2-default", "MODE": "0444"},
		Runner:         runner,
	})
	if err != nil {
		t.Fatal(err)
	}
	input := CreateOptions{
		Name: "acme",
		Vars: map[string]any{
			"SUBDOMAIN":    "acme",
			"PORT":         9090,
			"REPLICAS":     3,
			"STRIP":        true,
			"CMD":          []string{"/app/server", "--fast"},
			"RESOURCES":    map[string]any{"cpu": "0.5", "memory": "256Mi"},
			"PIN":          "007",
			"SECRET_REF":   "acme-api-key",
			"LITERAL_EXPR": "${{ env.SHOULD_NOT_EXPAND }}",
		},
	}
	if _, err := client.Create(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	if runner.domainCalls != 1 {
		t.Fatalf("expected 1 domains call, got %d", runner.domainCalls)
	}
	deployed := runner.specs["acme"]
	if deployed["vars"] != nil {
		t.Fatal("vars block leaked into deployed project")
	}
	if deployed["replicas"] != 3 || deployed["swarm"] != "core" {
		t.Fatalf("unexpected replicas/swarm: %+v", deployed)
	}
	endpoint := deployed["endpoint"].(map[string]any)
	if endpoint["port"] != 9090 || endpoint["route"] != "https://acme.cloud.example.com/app" || deployed["route"] != "https://acme.cloud.example.com/app" {
		t.Fatalf("unexpected endpoint: %+v", endpoint)
	}
	proxy := deployed["proxy"].(map[string]any)
	if proxy["stripPrefix"] != true {
		t.Fatalf("unexpected proxy: %+v", proxy)
	}
	if !reflect.DeepEqual(deployed["command"], []any{"/app/server", "--fast"}) {
		t.Fatalf("unexpected command: %#v", deployed["command"])
	}
	res := deployed["resources"].(map[string]any)
	if res["cpu"] != "0.5" || res["memory"] != "256Mi" {
		t.Fatalf("unexpected resources: %+v", res)
	}
	cfg := deployed["configs"].(map[string]any)["app"].(map[string]any)
	if cfg["mode"] != 0444 {
		t.Fatalf("unexpected mode: %#v", cfg["mode"])
	}
	content := cfg["content"].(string)
	if !strings.Contains(content, "host=cloud.example.com literal=${{ var.RAW }}") {
		t.Fatalf("unexpected config content: %q", content)
	}
	env := deployed["env"].(map[string]any)
	if env["PIN"] != "007" || env["APP_PORT"] != "9090" || env["TAG"] != "v2-default" || env["SERVER"] != "prod" || env["HOST"] != "local" || env["ARCH"] != "arm64" || env["INJECTED"] != "${{ env.SHOULD_NOT_EXPAND }}" {
		t.Fatalf("unexpected env: %#v", env)
	}
	secrets := deployed["secrets"].(map[string]any)
	if secrets["API_KEY"] != "secret://acme-api-key" {
		t.Fatalf("unexpected secret ref: %#v", secrets)
	}

	// Ensure with matching vars is idempotent; changed vars are rejected.
	if _, err := client.Ensure(context.Background(), input); err != nil {
		t.Fatalf("Ensure with identical vars failed: %v", err)
	}
	changed := input
	changed.Vars = map[string]any{}
	for k, v := range input.Vars {
		changed.Vars[k] = v
	}
	changed.Vars["PORT"] = 9091
	if _, err := client.Ensure(context.Background(), changed); err == nil {
		t.Fatal("expected Ensure with changed vars to fail")
	}

	// Upgrade applies updated vars cleanly.
	if _, err := client.Upgrade(context.Background(), changed); err != nil {
		t.Fatalf("Upgrade with changed vars failed: %v", err)
	}
	if runner.specs["acme"]["endpoint"].(map[string]any)["port"] != 9091 {
		t.Fatalf("Upgrade did not apply updated PORT: %+v", runner.specs["acme"]["endpoint"])
	}
}

func TestGoSDKVariableSafetyGuards(t *testing.T) {
	dir := t.TempDir()
	digest := "ghcr.io/acme/demo@sha256:" + strings.Repeat("b", 64)
	runner := &varMockRunner{specs: map[string]map[string]any{}}

	// Secret variable referenced outside secrets must fail.
	leakPath := filepath.Join(dir, "leak.hostlier")
	if err := os.WriteFile(leakPath, []byte("version: 2\nname: demo\nvars:\n  TOK:\n    secret: true\nsource:\n  image: "+digest+"\nendpoint:\n  exposure: public\n  port: 80\nenv:\n  BAD: ${{ var.TOK }}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	leakClient, err := Open(Options{BundlePath: leakPath, StateDirectory: filepath.Join(dir, "s1"), Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := leakClient.Create(context.Background(), CreateOptions{Name: "demo", Route: "demo.example.com", Vars: map[string]any{"TOK": "secret://x"}}); err == nil {
		t.Fatal("expected secret variable outside secrets to fail")
	}

	// Local build context injected via variable must fail after expansion.
	localPath := filepath.Join(dir, "local.hostlier")
	if err := os.WriteFile(localPath, []byte("version: 2\nname: demo\nsource: ${{ var.SRC }}\nendpoint:\n  exposure: public\n  port: 80\n"), 0600); err != nil {
		t.Fatal(err)
	}
	localClient, err := Open(Options{BundlePath: localPath, StateDirectory: filepath.Join(dir, "s2"), Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := localClient.Create(context.Background(), CreateOptions{Name: "demo", Route: "demo.example.com", Vars: map[string]any{"SRC": map[string]any{"container": map[string]any{"context": "."}}}}); err == nil {
		t.Fatal("expected local container source injected via variable to fail")
	}
}
