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
	data, _ := json.Marshal(installer.Installation{Proxy: "nginx-existing", Runtime: "docker", ControllerHostname: "hostlier.example.com"})
	// Restart settings must derive from the durable installation identity.
	if err := os.WriteFile(filepath.Join(dir, "installation.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	s := session{flags: map[string]string{}}
	settings, err := s.controllerSettings(dir)
	// Both the proxy mode and runtime must survive without explicit daemon flags.
	if err != nil || settings.proxy != "nginx-existing" || settings.runtime != "docker" {
		t.Fatal(settings, err)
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
