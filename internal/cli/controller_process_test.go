package cli

import (
	"slices"
	"testing"
)

func TestControllerArgumentsPassBooleanSwitchesBare(t *testing.T) {
	s := &session{flags: map[string]string{"dry-run": "true", "install-config": "true", "sqlite-only": "true", "source-stopped": "true", "input": "/tmp/b.tar"}}
	s.parsed.args = []string{"controller", "recover"}
	args := s.controllerArguments()
	for _, sw := range []string{"--dry-run", "--install-config", "--sqlite-only", "--source-stopped"} {
		if !slices.Contains(args, sw) {
			t.Fatalf("missing %s in %v", sw, args)
		}
	}
	if slices.Contains(args, "true") {
		t.Fatalf("boolean switch forwarded with a value: %v", args)
	}
	if i := slices.Index(args, "--input"); i < 0 || i+1 >= len(args) || args[i+1] != "/tmp/b.tar" {
		t.Fatalf("valued flag lost its value: %v", args)
	}
}
