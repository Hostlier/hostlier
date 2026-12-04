package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hostlier/internal/client"
	"hostlier/internal/fleet"
)

func TestManifestOnTargetRoutingAndPrecedence(t *testing.T) {
	home := t.TempDir()
	store := client.NewStore(home)
	if err := store.Save("vps", "https://vps.example.com", "vps", "vps"); err != nil {
		t.Fatal(err)
	}
	// Persist a global saved worker host ("saved-box") to verify .hostlier's `on` overrides it.
	if err := store.UseHost("vps", "saved-box"); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	digest := "hostlier.local/artifacts@sha256:" + strings.Repeat("a", 64)
	manifest := `version: 2
name: shop
on: mini-pc
source:
  image: ` + digest + `
endpoint:
  exposure: public
  port: 8080
  route: https://shop.apps.example.com
ingress:
  mode: relay
env:
  TARGET_HOST: ${{ hostlier.host }}
`
	if err := os.WriteFile(filepath.Join(dir, ".hostlier"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}

	var lastPlanBody map[string]any
	remote := &fakeClient{reply: func(c call) (any, error) {
		switch {
		case c.path == "/v1/hosts":
			return map[string]any{"hosts": map[string]any{"saved-box": fleet.HostRecord{Name: "saved-box"}}}, nil
		case c.method == "POST" && (c.path == "/v1/plans" || c.path == "/v1/hosts/mini-pc/proxy/plans" || c.path == "/v1/hosts/other-box/proxy/plans" || c.path == "/v1/hosts/gpu-box/proxy/plans"):
			raw, _ := json.Marshal(c.body)
			lastPlanBody = nil
			_ = json.Unmarshal(raw, &lastPlanBody)
			return map[string]any{"id": "plan-1", "fingerprint": "fp-1", "summary": "ok"}, nil
		default:
			return map[string]any{"name": "shop", "status": "running"}, nil
		}
	}}
	opts := Options{Home: home, CWD: dir, Client: remote}

	// 1. Default `plan` uses .hostlier's `on: mini-pc`, overriding saved `CurrentHost` ("saved-box").
	if _, err := invoke([]string{"plan"}, "", opts); err != nil {
		t.Fatalf("plan with manifest on failed: %v", err)
	}
	if got := remote.calls[len(remote.calls)-1].path; got != "/v1/hosts/mini-pc/proxy/plans" {
		t.Fatalf("expected manifest on route /v1/hosts/mini-pc/proxy/plans, got %s", got)
	}
	// Verify `on` was stripped from the spec sent to the controller and ${{ hostlier.host }} resolved to mini-pc.
	specMap, _ := lastPlanBody["spec"].(map[string]any)
	if _, leaked := specMap["on"]; leaked {
		t.Fatalf("expected spec.on to be stripped before controller submission, got %+v", specMap["on"])
	}
	envMap, _ := specMap["env"].(map[string]any)
	if envMap["TARGET_HOST"] != "mini-pc" {
		t.Fatalf("expected ${{ hostlier.host }} to resolve to mini-pc, got %+v", envMap["TARGET_HOST"])
	}

	// 2. Explicit CLI --on other-box overrides .hostlier's `on: mini-pc`.
	if _, err := invoke([]string{"plan", "--on", "other-box"}, "", opts); err != nil {
		t.Fatalf("plan with explicit --on failed: %v", err)
	}
	if got := remote.calls[len(remote.calls)-1].path; got != "/v1/hosts/other-box/proxy/plans" {
		t.Fatalf("expected explicit --on override /v1/hosts/other-box/proxy/plans, got %s", got)
	}

	// 3. Explicit CLI --on local overrides .hostlier's `on: mini-pc` and targets the master directly.
	if _, err := invoke([]string{"plan", "--on", "local"}, "", opts); err != nil {
		t.Fatalf("plan with explicit --on local failed: %v", err)
	}
	if got := remote.calls[len(remote.calls)-1].path; got != "/v1/plans" {
		t.Fatalf("expected explicit --on local to target master /v1/plans, got %s", got)
	}

	// 4. Named-app commands in the project directory route to `mini-pc` ONLY for the matching app name.
	if _, err := invoke([]string{"status", "shop"}, "", opts); err != nil {
		t.Fatalf("status shop failed: %v", err)
	}
	if got := remote.calls[len(remote.calls)-1].path; got != "/v1/hosts/mini-pc/proxy/apps/shop" {
		t.Fatalf("expected matching app status to route to mini-pc, got %s", got)
	}
	if _, err := invoke([]string{"status", "other-app"}, "", opts); err != nil {
		t.Fatalf("status other-app failed: %v", err)
	}
	if got := remote.calls[len(remote.calls)-1].path; got != "/v1/hosts/saved-box/proxy/apps/other-app" {
		t.Fatalf("expected non-matching app status to keep saved-box, got %s", got)
	}
	if _, err := invoke([]string{"list"}, "", opts); err != nil {
		t.Fatalf("list failed: %v", err)
	}
	if got := remote.calls[len(remote.calls)-1].path; got != "/v1/hosts/saved-box/proxy/apps" {
		t.Fatalf("expected list to keep saved-box, got %s", got)
	}

	// 5. Templated `on: ${{ var.host }}` applies after variable expansion and strips spec.on.
	tplPath := filepath.Join(dir, "templated.hostlier")
	tplManifest := `version: 2
name: shop
vars:
  host:
    default: mini-pc
on: ${{ var.host }}
source:
  image: ` + digest + `
endpoint:
  exposure: public
  port: 8080
  route: https://shop.apps.example.com
`
	if err := os.WriteFile(tplPath, []byte(tplManifest), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := invoke([]string{"plan", "--file", tplPath, "--var", "host=gpu-box"}, "", opts); err != nil {
		t.Fatalf("templated plan failed: %v", err)
	}
	if got := remote.calls[len(remote.calls)-1].path; got != "/v1/hosts/gpu-box/proxy/plans" {
		t.Fatalf("expected templated on to route to gpu-box, got %s", got)
	}
	specMap, _ = lastPlanBody["spec"].(map[string]any)
	if _, leaked := specMap["on"]; leaked {
		t.Fatalf("expected templated spec.on to be stripped, got %+v", specMap["on"])
	}

	// 6. Offline `validate` accepts valid `on` and rejects invalid `on`.
	if _, err := invoke([]string{"validate"}, "", opts); err != nil {
		t.Fatalf("validate failed: %v", err)
	}
	badPath := filepath.Join(dir, "bad.hostlier")
	badManifest := `version: 2
name: shop
on: BAD_HOST
source:
  image: ghcr.io/example/shop:v1
endpoint:
  exposure: public
  port: 8080
  route: https://shop.apps.example.com
`
	if err := os.WriteFile(badPath, []byte(badManifest), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := invoke([]string{"validate", "--file", badPath}, "", opts); err == nil {
		t.Fatal("expected validate to reject invalid on value")
	}
}
