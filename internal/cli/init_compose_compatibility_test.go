package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	"hostlier/internal/config"
	"hostlier/internal/model"
)

const composeCompatibilityFixture = `name: conversion_demo
x-base: &base
  image: busybox:1.37
  entrypoint: '/bin/sh -c'
  command: 'echo "hello world" "" $$HOME'
  healthcheck:
    test: 'test -f "/tmp/ready flag"'
  cpus: 0.5
  mem_limit: 128m
  deploy:
    replicas: 2
    resources:
      limits: {cpus: '0.50', memory: '134217728'}
  stop_grace_period: 1m30s
services:
  web_api:
    <<: *base
    ports: ['8080:8080']
    x-private-metadata: fixture-metadata-must-not-ship
`

// TestComposeCompatibilityConversion exercises fragments, portable names and resource semantics through the CLI.
func TestComposeCompatibilityConversion(t *testing.T) {
	root := composeFixture(t, composeCompatibilityFixture)
	before := initTree(t, root)
	args := []string{"init", "--compose", "compose.yaml", "--dependencies", "none"}
	preview, err := invoke(append(args, "--dry-run", "--json"), "", initOptions(t, root))
	// Preview must not execute command substitutions, build files or copy extension metadata.
	if err != nil || strings.Contains(preview, "fixture-metadata-must-not-ship") || !reflect.DeepEqual(before, initTree(t, root)) {
		t.Fatal("unsafe conversion preview", err)
	}
	// The generated manifest must pass the same validators used by deployment.
	if _, err := invoke(args, "", initOptions(t, root)); err != nil {
		t.Fatal(err)
	}
	p := initReadProject(t, filepath.Join(root, ".hostlier"))
	assertComposeCompatibilityProject(t, p)
	// Conversion preserves authored Compose and Dockerfile input bytes.
	for path, original := range before {
		if initTree(t, root)[path] != original { // Every source remains owned by the caller.
			t.Fatal("conversion changed a source file")
		}
	}
}

// assertComposeCompatibilityProject checks runtime inputs rather than YAML formatting.
func assertComposeCompatibilityProject(t *testing.T, p model.Project) {
	t.Helper()
	// Names are normalized while literal argv retain quotes' intended argument boundaries.
	if p.Name != "web-api" || !reflect.DeepEqual(p.Command, []string{"/bin/sh", "-c"}) || !reflect.DeepEqual(p.Args, []string{"echo", "hello world", "", "$HOME"}) {
		t.Fatal("name or argv changed", p)
	}
	// String health tests are one shell script, unlike ordinary command strings.
	if !reflect.DeepEqual(p.Health.Exec, []string{"/bin/sh", "-c", `test -f "/tmp/ready flag"`}) {
		t.Fatal(p.Health)
	}
	// Equivalent resource declarations merge without rounding or last-write-wins behavior.
	if !reflect.DeepEqual(p.Resources, &model.Limits{CPU: "0.5", Memory: "131072Ki"}) || p.Replicas == nil || *p.Replicas != 2 || p.Shutdown.GraceSeconds != 90 {
		t.Fatal("resource or lifecycle settings changed", p)
	}
}

// TestComposeYAMLMergePrecedence verifies explicit overrides, ordered merge sequences and environment aliases.
func TestComposeYAMLMergePrecedence(t *testing.T) {
	document := `x-first: &first {image: redis:7, command: [first]}
x-second: &second {image: postgres:17, command: [second]}
x-env: &env {TOKEN: private-marker-do-not-copy, NODE_ENV: production}
services:
  cache_service:
    command: [override]
    <<: [*first, *second]
    environment: *env
    volumes: [cache_data:/data]
  other:
    <<: [*first, *second]
volumes:
  cache_data: {}
`
	apps, err := detectComposeApps(composeFixture(t, document), "compose.yaml", "amd64")
	// Earlier merge operands take precedence, then explicit values override all inherited values.
	if err != nil {
		t.Fatal(err)
	}
	cache, other := apps["cache_service"].Project, apps["other"].Project
	// Fragment reuse must not share mutable settings between generated services.
	if cache.Source.Image != "redis:7" || other.Source.Image != "redis:7" || !reflect.DeepEqual(cache.Args, []string{"override"}) || !reflect.DeepEqual(other.Args, []string{"first"}) {
		t.Fatal("merge precedence changed")
	}
	// All generated names, including secrets and volumes, use one normalized identity.
	if cache.Name != "cache-service" || cache.Volumes["cache-data"].Mount != "/data" || cache.Secrets["TOKEN"] != "cache-service-TOKEN" {
		t.Fatal("normalized references diverged")
	}
	raw, _ := json.Marshal(apps)
	// Expanded aliases must not bypass environment-value privacy.
	if strings.Contains(string(raw), "private-marker-do-not-copy") {
		t.Fatal("an aliased environment value leaked")
	}
}

// TestComposeExposureDoesNotBecomePublic keeps internal and interface-bound listeners private.
func TestComposeExposureDoesNotBecomePublic(t *testing.T) {
	cases := map[string]string{
		"expose: [8080]":                 "private",
		"ports: ['127.0.0.1:8080:8080']": "private",
		"ports: [{target: 8080, published: '8080', host_ip: '::1'}]":          "private",
		"ports: [{target: 8080, published: '8080', host_ip: '192.168.1.10'}]": "private",
		"ports: ['8080:8080']": "public",
		"ports: [{target: 8080, published: '8080', host_ip: '::'}]": "public",
	}
	// Publication must follow the source declaration rather than a default public route.
	for declaration, want := range cases {
		root := composeFixture(t, "services:\n  web:\n    image: example/web:1\n    "+declaration+"\n    healthcheck: {test: [CMD, /app/health]}\n")
		apps, err := detectComposeApps(root, "compose.yaml", "amd64")
		if err != nil || apps["web"].Project.Endpoint.Exposure != want { // Every supported publication form has the same boundary.
			t.Fatal(declaration, err)
		}
	}
}

// TestComposeExplicitRoutePublishesPrivateSelection makes publication an explicit user override.
func TestComposeExplicitRoutePublishesPrivateSelection(t *testing.T) {
	root := composeFixture(t, "services: {web: {image: example/web:1, expose: [8080]}}\n")
	_, err := invoke([]string{"init", "--compose", "compose.yaml", "--route", "web.example.com"}, "", initOptions(t, root))
	// An explicit public route allows the normal HTTP readiness contract.
	if err != nil {
		t.Fatal(err)
	}
	p := initReadProject(t, filepath.Join(root, ".hostlier"))
	// Publication is authorized by the flag, not inferred from expose.
	if p.Endpoint.Exposure != "public" || p.Endpoint.Route != "web.example.com" {
		t.Fatal(p.Endpoint)
	}
}

// TestComposeNullCommandsAndLiteralDollars preserves image defaults and escaped runtime variables.
func TestComposeNullCommandsAndLiteralDollars(t *testing.T) {
	document := "services: {web: {image: redis:7, entrypoint: null, command: null, healthcheck: {test: 'test -n \"$$HOME\"'}}}\n"
	apps, err := detectComposeApps(composeFixture(t, document), "compose.yaml", "amd64")
	// Null does not clear an image command or entrypoint.
	if err != nil || apps["web"].Project.Command != nil || apps["web"].Project.Args != nil {
		t.Fatal("null command changed defaults", err)
	}
	// Escaped variables remain for the eventual container's shell, without a host lookup.
	if !reflect.DeepEqual(apps["web"].Project.Health.Exec, []string{"/bin/sh", "-c", `test -n "$HOME"`}) {
		t.Fatal("dollar escaping changed")
	}
}

// TestComposeCommandSubstitutionsStayInert proves detection never executes either shell substitution form.
func TestComposeCommandSubstitutionsStayInert(t *testing.T) {
	root := composeFixture(t, "")
	marker := filepath.Join(root, "must-not-exist")
	commands := []string{"echo `touch " + marker + "`", "echo $$(touch " + marker + ")"}
	// Both syntaxes remain process arguments for a future runtime, never local execution requests.
	for _, command := range commands {
		document := fmt.Sprintf("services: {web: {image: redis:7, command: %q}}\n", command)
		// Each source fixture deliberately names an observable, disposable side effect.
		if err := os.WriteFile(filepath.Join(root, "compose.yaml"), []byte(document), 0600); err != nil {
			t.Fatal(err)
		}
		before := initTree(t, root)
		_, err := detectComposeApps(root, "compose.yaml", "amd64")
		// Detection may parse the script text but cannot create the marker or change any project file.
		if err != nil || !reflect.DeepEqual(before, initTree(t, root)) {
			t.Fatal("command substitution was executed or rejected unexpectedly", err)
		}
	}
}

// TestComposeCompatibilityRejections preserves invalid or unrepresentable inputs without leaking scalar values.
func TestComposeCompatibilityRejections(t *testing.T) {
	cases := []string{
		"services: {web_api: {image: redis:7}, web-api: {image: redis:7}}",
		"services: {web: {image: redis:7}}\nvolumes: {cache_data: {}, cache-data: {}}",
		"services: {web: {<<: [1], image: redis:7}}",
		"services: {web: {image: redis:7, image: postgres:17}}",
		"services: {web: {image: redis:7, x-one: 1, x-one: 2}}",
		"services: {web: {image: redis:7, command: 'echo first && private-marker-do-not-copy'}}",
		"services: {web: {image: redis:7, command: ''}}",
		"services: {web: {image: 'https://registry.example.com/private-marker-do-not-copy'}}",
		"services: {web: {image: 'redis@sha256:invalid-private-marker-do-not-copy'}}",
		"services: {web: {image: redis:7, mem_limit: 1025}}",
		"services: {web: {image: redis:7, mem_limit: 999999999999999999999g}}",
		"services: {web: {image: redis:7, cpus: 0}}",
		"services: {web: {image: redis:7, cpus: 1, deploy: {resources: {limits: {cpus: 2}}}}}",
		"services: {web: {image: redis:7, scale: 1, deploy: {replicas: 2}}}",
		"services: {web: {image: redis:7, deploy: {resources: {reservations: {cpus: 1}}}}}",
		"services: {web: {image: redis:7, stop_grace_period: 500ms}}",
		"services: {web: {image: redis:7, stop_grace_period: 11m}}",
	}
	// Every error must precede scaffold creation and preserve the original Compose bytes.
	for _, document := range cases {
		root := composeFixture(t, document)
		before := initTree(t, root)
		out, err := invoke([]string{"init", "--compose", "compose.yaml", "--dependencies", "none", "--dry-run"}, "", initOptions(t, root))
		if err == nil || !reflect.DeepEqual(before, initTree(t, root)) { // Unsupported behavior cannot become an apparently successful conversion.
			t.Fatal("invalid conversion accepted", err)
		}
		if strings.Contains(out+err.Error(), "private-marker-do-not-copy") { // Diagnostics identify fields rather than rejected private values.
			t.Fatal("private source appeared in a diagnostic")
		}
	}
}

// TestComposeAliasExpansionBounds rejects cyclic and exponentially expanding fragments.
func TestComposeAliasExpansionBounds(t *testing.T) {
	document := "x-a: &a [one, two, three, four]\n"
	// Repeated aliases have a small file representation but an exponentially large expansion.
	for i := 1; i < 9; i++ {
		previous := "a"
		if i > 1 { // Every generated alias refers to its preceding level.
			previous = fmt.Sprintf("a%d", i-1)
		}
		document += fmt.Sprintf("x-a%d: &a%d [*%s, *%s, *%s, *%s]\n", i, i, previous, previous, previous, previous)
	}
	document += "services: {web: {image: redis:7}}\n"
	_, err := detectComposeApps(composeFixture(t, document), "compose.yaml", "amd64")
	// Limits apply even when the explosive fragment is extension metadata.
	if err == nil || !strings.Contains(err.Error(), "expansion limits") {
		t.Fatal("alias expansion was not bounded", err)
	}
}

// TestComposeParserParity compares a real Docker Compose normalization without starting containers.
func TestComposeParserParity(t *testing.T) {
	// Ordinary unit tests must not require Docker installation or access to its daemon.
	if os.Getenv("HOSTLIER_COMPOSE_CONFORMANCE") != "1" {
		t.Skip("set HOSTLIER_COMPOSE_CONFORMANCE=1 to compare with docker compose config")
	}
	root := composeFixture(t, composeCompatibilityFixture)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "compose", "--project-directory", root, "-f", filepath.Join(root, "compose.yaml"), "config", "--format", "json")
	output, err := cmd.CombinedOutput()
	// The generated fixture uses no external files, daemon requests or secret lookups.
	if err != nil {
		t.Fatalf("docker compose config failed: %v\n%s", err, output)
	}
	// Compose escapes every dollar again when serializing config, including JSON, for round trips.
	// See docker/compose cmd/compose/config.go: escapeDollarSign; undo output escaping, not interpolation.
	output = bytes.ReplaceAll(output, []byte("$$"), []byte("$"))
	assertComposeParserParity(t, root, output)
}

// assertComposeParserParity compares normalized process and allocation semantics, not incidental YAML defaults.
func assertComposeParserParity(t *testing.T, root string, output []byte) {
	t.Helper()
	var normalized struct {
		Services map[string]struct {
			Command, Entrypoint []string
			Healthcheck         struct{ Test []string }
			MemLimit            json.Number `json:"mem_limit"`
			CPUs                json.Number `json:"cpus"`
			StopGracePeriod     string      `json:"stop_grace_period"`
			Deploy              struct{ Replicas *int }
		}
	}
	// Docker's canonical JSON is an independent oracle for field-level conversion.
	if err := json.Unmarshal(output, &normalized); err != nil {
		t.Fatal(err)
	}
	apps, err := detectComposeApps(root, "compose.yaml", "amd64")
	if err != nil { // Both parsers must accept the same source fixture.
		t.Fatal(err)
	}
	want, got := normalized.Services["web_api"], apps["web_api"].Project
	if !reflect.DeepEqual(want.Command, got.Args) || !reflect.DeepEqual(want.Entrypoint, got.Command) { // Tokenization must agree on quoted and empty arguments.
		t.Fatalf("command tokenization differs from Docker Compose: command %q / %q, entrypoint %q / %q", want.Command, got.Args, want.Entrypoint, got.Command)
	}
	bytes, err := config.ParseMemory(got.Resources.Memory)
	wantBytes, parseErr := want.MemLimit.Int64()
	if err != nil || parseErr != nil || bytes != wantBytes { // Converted memory must retain the exact byte allocation.
		t.Fatal("memory quantity differs from Docker Compose")
	}
	if !reflect.DeepEqual(want.Healthcheck.Test, []string{"CMD-SHELL", got.Health.Exec[2]}) { // Health strings must remain one shell script.
		t.Fatal("healthcheck differs from Docker Compose")
	}
	assertComposeLifecycleParity(t, got, want.CPUs, want.StopGracePeriod, want.Deploy.Replicas)
}

// assertComposeLifecycleParity compares effective allocation, scaling and stop timeout with Compose's model.
func assertComposeLifecycleParity(t *testing.T, got model.Project, cpus json.Number, grace string, replicas *int) {
	t.Helper()
	wantCPU, err := cpus.Float64()
	gotCPU, parseErr := strconv.ParseFloat(got.Resources.CPU, 64)
	// Numeric spelling must not change the effective CPU allocation.
	if err != nil || parseErr != nil || wantCPU != gotCPU {
		t.Fatal("CPU limit differs from Docker Compose")
	}
	wantGrace, err := time.ParseDuration(grace)
	// Scaling and whole-second shutdown periods must survive normalization exactly.
	if err != nil || wantGrace != time.Duration(got.Shutdown.GraceSeconds)*time.Second || !reflect.DeepEqual(replicas, got.Replicas) {
		t.Fatal("lifecycle settings differ from Docker Compose")
	}
}

// TestComposeMemoryQuantities checks decimal quantities without floating-point rounding.
func TestComposeMemoryQuantities(t *testing.T) {
	values := map[string]string{"1.5g": "1572864Ki", "512M": "524288Ki", "1024": "1Ki", "1024kb": "1024Ki"}
	// All accepted representations have an exact binary-byte interpretation.
	for value, want := range values {
		got, err := composeMemory(&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value})
		if err != nil || got != want { // Unit conversion may never round a requested limit.
			t.Fatal(value, got, err)
		}
	}
}
