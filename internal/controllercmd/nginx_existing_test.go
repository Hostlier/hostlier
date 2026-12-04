package controllercmd

import (
	"encoding/json"
	"hostlier/internal/installer"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExistingNginxSelectionSurvivesRestart preserves installed runtime selection.
func TestExistingNginxSelectionSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	data, _ := json.Marshal(installer.Installation{Proxy: "nginx-existing", Runtime: "k3s", ControllerHostname: "hostlier.example.com"})
	// Restart settings must derive from the durable installation identity.
	if err := os.WriteFile(filepath.Join(dir, "installation.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	s := session{flags: map[string]string{}}
	settings, err := s.controllerSettings(dir)
	// Both the proxy mode and runtime must survive without explicit daemon flags.
	if err != nil || settings.proxy != "nginx-existing" || settings.runtime != "k3s" {
		t.Fatal(settings, err)
	}
}

// TestRemovedDockerRuntimeRejected stops a daemon recorded on or configured with Docker.
func TestRemovedDockerRuntimeRejected(t *testing.T) {
	s := session{flags: map[string]string{"runtime": "docker"}}
	if _, err := s.selectedRuntime("k3s"); err == nil || !strings.Contains(err.Error(), "removed") {
		t.Fatal("explicit docker flag accepted", err)
	}
	s.flags = map[string]string{}
	if _, err := s.selectedRuntime("docker"); err == nil || !strings.Contains(err.Error(), "v0.1.17") {
		t.Fatal("recorded docker runtime accepted", err)
	}
}

// TestRemovedProxyModesRejected stops a daemon recorded on a removed mode instead of falling back to Caddy.
func TestRemovedProxyModesRejected(t *testing.T) {
	for _, removed := range []string{"nginx", "nginx-gateway"} {
		s := session{flags: map[string]string{"proxy": removed}}
		if _, err := s.selectedProxy("caddy"); err == nil || !strings.Contains(err.Error(), "removed") {
			t.Fatal(removed, err)
		}
		s.flags = map[string]string{}
		if _, err := s.selectedProxy(removed); err == nil {
			t.Fatal("recorded", removed, "accepted")
		}
	}
}
