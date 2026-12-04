package runtime

import (
	"encoding/json"
	"strings"
	"testing"

	"hostlier/internal/model"
)

// TestCaddySegmentRouting checks prefix boundaries, redirects and optional path stripping.
func TestCaddySegmentRouting(t *testing.T) {
	route, e := BuildCaddyRoute(model.Project{Name: "app", Route: "example.com/app", Proxy: &model.Proxy{StripPrefix: true}}, "127.0.0.1:8000")
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := json.Marshal(route)
	for _, part := range []string{`"path":["/app","/app/*"]`, `"Location":["/app/"]`, `"strip_path_prefix":"/app"`, `"dial":"127.0.0.1:8000"`} {
		if !strings.Contains(string(raw), part) {
			t.Fatalf("missing %s: %s", part, raw)
		}
	}
}

// TestMemoryAndPrivateAdmin covers byte conversion, overflow and private administration boundaries.
func TestMemoryAndPrivateAdmin(t *testing.T) {
	n, e := ParseMemory("512Mi")
	if e != nil || n != 536870912 {
		t.Fatalf("%d %v", n, e)
	}
	if _, e = ParseMemory("999999999999999999999999Ti"); e == nil {
		t.Fatal("overflowing memory accepted")
	}
	if _, e = ParseMemory("invalid"); e == nil {
		t.Fatal("invalid memory accepted")
	}
	if _, e = New(Options{Type: "unsupported", StateDir: t.TempDir()}); e == nil {
		t.Fatal("unsupported runtime accepted")
	}
	if _, e = New(Options{Type: "docker", StateDir: t.TempDir()}); e == nil || !hasCode(e, "UNSUPPORTED_RUNTIME") {
		t.Fatalf("docker runtime accepted or wrong error: %v", e)
	}
	adapter, e := New(Options{StateDir: t.TempDir()})
	if e != nil || adapter.Name() != "k3s" {
		t.Fatalf("default runtime want k3s, got adapter=%v err=%v", adapter, e)
	}
	if _, e = New(Options{StateDir: t.TempDir(), CaddyAdmin: "http://0.0.0.0:2019"}); e == nil {
		t.Fatal("public admin accepted")
	}
}
