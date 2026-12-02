package resourceclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"hostlier/internal/model"
)

// TestStreamingFallsBackToLegacyPackage verifies that an older installed resource package binary
// whose strict JSON decoder rejects "dataFile" still succeeds for <=64 MiB backups and restores.
func TestStreamingFallsBackToLegacyPackage(t *testing.T) {
	dir := t.TempDir()
	packages := filepath.Join(dir, "packages")
	if err := os.Mkdir(packages, 0700); err != nil {
		t.Fatal(err)
	}
	payload := []byte("legacy-postgres-dump-bytes")
	b64 := base64.StdEncoding.EncodeToString(payload)
	restoredMarker := filepath.Join(dir, "restored-inline")

	// Simulate an older package binary whose DisallowUnknownFields rejects any request containing "dataFile".
	script := `#!/bin/sh
body=$(cat)
case "$body" in
  *'"dataFile"'*)
    exit 1
    ;;
  *'"operation":"plan"'*)
    printf '%s' '{"version":1,"plan":{"spec":{"name":"db","type":"postgres","storage":"1Gi"},"changes":[]}}'
    ;;
  *'"operation":"backup"'*)
    printf '{"version":1,"data":"%s"}' '` + b64 + `'
    ;;
  *'"operation":"restore"'*)
    printf '%s' "$body" > '` + restoredMarker + `'
    printf '%s' '{"version":1}'
    ;;
  *)
    exit 1
    ;;
esac
`
	pkgPath := filepath.Join(packages, "postgres")
	if err := os.WriteFile(pkgPath, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "resources-docker.json"), []byte(`{"db":{"name":"db","type":"postgres"}}`), 0600); err != nil {
		t.Fatal(err)
	}

	m, err := New(Options{StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := m.Plan(context.Background(), model.ResourceSpec{Type: "postgres", Name: "db", Storage: "1Gi"})
	if err != nil {
		t.Fatal(err)
	}
	approved := model.ResourceContext{PackageDigest: plan.Spec.PackageDigest}

	// BackupTo must automatically fall back to legacy inline Backup when dataFile is rejected.
	var buf bytes.Buffer
	n, err := m.BackupTo(context.Background(), "db", approved, &buf)
	if err != nil {
		t.Fatalf("BackupTo legacy fallback failed: %v", err)
	}
	if n != int64(len(payload)) || !bytes.Equal(buf.Bytes(), payload) {
		t.Fatalf("BackupTo got %d bytes %q, want %q", n, buf.String(), string(payload))
	}

	// RestoreFrom must automatically fall back to legacy inline Restore when dataFile is rejected.
	if err := m.RestoreFrom(context.Background(), "db", bytes.NewReader(payload), int64(len(payload)), approved); err != nil {
		t.Fatalf("RestoreFrom legacy fallback failed: %v", err)
	}
	recorded, err := os.ReadFile(restoredMarker)
	if err != nil || !bytes.Contains(recorded, []byte(b64)) {
		t.Fatalf("expected legacy inline restore payload to reach package, got err=%v body=%s", err, string(recorded))
	}
}
