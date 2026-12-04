package resources

import (
	"context"
	"os"
	"strings"
	"testing"

	"hostlier/internal/model"
)

// TestPlanIsReadOnlyAndRejectsUnsupportedChanges checks immutable read-only plans and invalid resource requests.
func TestPlanIsReadOnlyAndRejectsUnsupportedChanges(t *testing.T) {
	dir := t.TempDir()
	manager, err := New(Options{StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if manager.Name() != "k3s" {
		t.Fatalf("expected default resource backend k3s, got %q", manager.Name())
	}
	spec := model.ResourceSpec{Name: "database", Type: "postgres", Storage: "1Gi"}
	plan, err := manager.Plan(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan.Spec.Image, "@sha256:") {
		t.Fatal("image not immutable")
	}
	files, _ := os.ReadDir(dir)
	if len(files) != 0 {
		t.Fatal("planning changed state")
	}
	for _, bad := range []model.ResourceSpec{{Name: "db", Type: "mysql", Storage: "1Gi"}, {Name: "db", Type: "postgres", Storage: "0Gi"}, {Name: "db", Type: "postgres", Storage: "999999999999999999999999Gi"}, {Name: "db", Type: "postgres", Storage: "1Gi", Image: "postgres:latest"}, {Name: "../db", Type: "redis", Storage: "1Gi"}} {
		if _, err = manager.Plan(context.Background(), bad); err == nil {
			t.Fatalf("accepted unsupported spec %#v", bad)
		}
	}
}

// TestDockerResourceBackendRejected verifies explicit Docker resource selection fails cleanly.
func TestDockerResourceBackendRejected(t *testing.T) {
	if _, err := New(Options{Type: "docker", StateDir: t.TempDir()}); err == nil {
		t.Fatal("expected docker resource backend to be rejected")
	}
}
