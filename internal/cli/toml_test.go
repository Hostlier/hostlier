package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCLIAutoDiscoversHostlierTOML verifies validate discovers hostlier.toml when .hostlier is absent.
func TestCLIAutoDiscoversHostlierTOML(t *testing.T) {
	dir := t.TempDir()
	content := `
version = 2
kind = "cron"
name = "ping-api"
schedule = "*/5 * * * *"
http.method = "POST"
http.url = "https://api.example.com/ping"
`
	if err := os.WriteFile(filepath.Join(dir, "hostlier.toml"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	err := RunWithOptions(
		context.Background(),
		[]string{"validate", "--json"},
		strings.NewReader(""),
		&out,
		&errOut,
		Options{Home: t.TempDir(), CWD: dir},
	)
	if err != nil {
		t.Fatalf("hostlier validate on hostlier.toml failed: %v %s", err, errOut.String())
	}
	if !strings.Contains(out.String(), `"valid":true`) || !strings.Contains(out.String(), `"name":"ping-api"`) {
		t.Fatalf("unexpected validate output: %s", out.String())
	}
}
