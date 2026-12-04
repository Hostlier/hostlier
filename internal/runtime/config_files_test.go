package runtime

import (
	"hostlier/internal/model"
	"strings"
	"testing"
)

// TestManagedConfigRejectsMissingSecret prevents empty secret fallback or primary-to-member leakage.
func TestManagedConfigRejectsMissingSecret(t *testing.T) {
	_, err := configFileContent(model.ConfigFile{Secret: "token"}, "worker", "token", map[string]string{"files/token": "primary-only"})
	if err == nil {
		t.Fatal("primary secret exposed to member")
	}
}

// TestK3sManagedConfigFilesAndNamedPorts retain native immutable file and service semantics.
func TestK3sManagedConfigFilesAndNamedPorts(t *testing.T) {
	adapter, err := New(Options{Type: "k3s", StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	p := model.Project{Version: 2, Name: "engine", Image: "example/engine@sha256:" + strings.Repeat("a", 64), Port: 8081, Route: "engine.example.com", Endpoint: &model.Endpoint{Port: 8081, Exposure: "public"}, Endpoints: map[string]model.Endpoint{"http": {Port: 8081, Exposure: "public"}, "grpc": {Port: 50051, Exposure: "public"}}, Configs: map[string]model.ConfigFile{"settings": {Mount: "/app/engine.yaml", Content: "server: {}"}, "token": {Mount: "/run/token", Secret: "token"}}}
	manifests, err := adapter.(*K3s).K3sManifests(p, model.DeployContext{OperationID: "revision-one", Secrets: map[string]string{"files/token": "secret-value"}})
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, manifest := range manifests {
		if manifest["immutable"] == true {
			count++
		}
	}
	if count != 2 || len(servicePorts(p)) != 2 {
		t.Fatalf("immutable files=%d", count)
	}
}

// TestK3sConfigSecretsCannotFallBackToEmpty prevents a missing pinned revision from producing an apparently valid Pod.
func TestK3sConfigSecretsCannotFallBackToEmpty(t *testing.T) {
	p := model.Project{Version: 2, Configs: map[string]model.ConfigFile{"token": {Mount: "/run/token", Secret: "private"}}}
	if err := validateGroupConfigValues(p, map[string]string{"worker/files/token": "sibling"}); err == nil {
		t.Fatal("missing primary file secret accepted")
	}
	if err := validateGroupConfigValues(p, map[string]string{"files/token": ""}); err != nil {
		t.Fatal(err)
	}
}
