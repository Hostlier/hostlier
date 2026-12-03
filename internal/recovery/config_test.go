package recovery

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRecoveryConfigurationProtectsKeys validates relocatable private credentials without making network requests.
func TestRecoveryConfigurationProtectsKeys(t *testing.T) {
	dir := t.TempDir()
	for name, value := range map[string]string{"access": "fixture-access", "secret": "fixture-secret", "key": strings.Repeat("a", 64)} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "recovery.yaml")
	configuration := "destinations:\n  - id: offsite\n    endpoint: %s\n    region: region\n    bucket: database\n    prefix: controller\n    accessKeyFile: access\n    secretKeyFile: secret\n    encryptionKeyFile: key\n"
	writeConfig := func(endpoint string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(fmt.Sprintf(configuration, endpoint)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig("https://storage.example")
	loaded, err := Load(path)
	if err != nil || len(loaded) != 1 {
		t.Fatal(err)
	}
	for _, endpoint := range []string{"http://storage.example", "https://user:pass@storage.example", "https://storage.example/path", "https://storage.example?query=value"} {
		writeConfig(endpoint)
		if _, err = Load(path); err == nil {
			t.Fatal("unsafe endpoint accepted", endpoint)
		}
	}
	writeConfig("https://storage.example")
	checkPrivateRecoveryFiles(t, path, dir)
}

// checkPrivateRecoveryFiles rejects shared key material and symlink substitution before constructing an SDK client.
func checkPrivateRecoveryFiles(t *testing.T, path, dir string) {
	t.Helper()
	key := filepath.Join(dir, "key")
	if err := os.Chmod(key, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("shared encryption key accepted")
	}
	if err := os.Chmod(key, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(key, key+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(key+".real", key); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("symlinked encryption key accepted")
	}
}
