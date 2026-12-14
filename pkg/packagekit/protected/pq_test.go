package protected

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPostQuantumSealedPlanArtifact(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "protected")
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	b := Binding{Owner: "app-1", Operation: "apply", Config: "cfg", Executable: "bin", Bundle: "bnd", Source: "src", Backend: "bk", State: "st"}
	h, err := s.Save(b, []byte("terraform-plan-secret-bytes"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, h.ID+".plan"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(raw, []byte(planPQ1Magic)) {
		t.Fatalf("expected %q magic prefix on sealed plan", planPQ1Magic)
	}
	loaded, err := s.Load(h, b)
	if err != nil || string(loaded) != "terraform-plan-secret-bytes" {
		t.Fatalf("Load failed: loaded=%q err=%v", string(loaded), err)
	}
	// Flipping a byte inside the ML-KEM-1024 ciphertext must reject the artifact.
	raw[len(planPQ1Magic)+16] ^= 0x01
	if err := os.WriteFile(filepath.Join(root, h.ID+".plan"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(h, b); err == nil {
		t.Fatal("expected tampered PQ plan artifact to fail Load")
	}
}
