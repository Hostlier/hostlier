package runtime

import (
	"encoding/json"
	"hostlier/internal/model"
	"strings"
	"testing"
)

// TestReplicaCapabilities rejects unsupported layouts before providers are invoked.
func TestReplicaCapabilities(t *testing.T) {
	count := 3
	spec := model.Project{Replicas: &count}
	if err := validateReplicas(spec, "k3s"); err != nil {
		t.Fatal(err)
	}
	spec.Volumes = map[string]model.Volume{"data": {Mount: "/data", Size: "1Gi"}}
	if validateReplicas(spec, "k3s") == nil {
		t.Fatal("persistent multiple writers accepted")
	}
}

// TestK3sReplicaManifest verifies explicit zero and positive desired counts reach the workload.
func TestK3sReplicaManifest(t *testing.T) {
	adapter, err := New(Options{Type: "k3s", StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	k := adapter.(*K3s)
	for _, count := range []int{0, 3} {
		spec := model.Project{Name: "app", Image: "nginx@sha256:" + strings.Repeat("a", 64), Port: 80, Replicas: &count}
		manifests, err := k.K3sManifests(spec, model.DeployContext{OperationID: "replica-plan"})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(manifests)
		expected := `"replicas":0`
		if count == 3 {
			expected = `"replicas":3`
		}
		if !strings.Contains(string(raw), expected) {
			t.Fatal(string(raw))
		}
	}
}
