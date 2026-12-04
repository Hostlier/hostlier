package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v5"
	hostlierschema "hostlier/schema"
)

func TestSchemaCommandPrintsEmbeddedJSONSchemaOffline(t *testing.T) {
	cwd := t.TempDir()
	client := &fakeClient{}
	output, err := invoke([]string{"schema"}, "", Options{CWD: cwd, Home: filepath.Join(cwd, "no-profile"), Client: client})
	if err != nil {
		t.Fatalf("hostlier schema failed: %v", err)
	}
	if len(client.calls) != 0 {
		t.Fatalf("hostlier schema must stay offline, got calls: %+v", client.calls)
	}
	if strings.TrimSpace(output) != strings.TrimSpace(string(hostlierschema.HostlierJSON)) {
		t.Fatal("hostlier schema output did not match embedded schema/hostlier.schema.json")
	}
	if _, err := jsonschema.CompileString("hostlier.schema.json", output); err != nil {
		t.Fatalf("hostlier schema output is not a valid JSON Schema: %v", err)
	}
}

func TestSchemaCommandOutputAndConflictProtection(t *testing.T) {
	cwd := t.TempDir()
	target := filepath.Join(cwd, "schemas", "hostlier.schema.json")

	out, err := invoke([]string{"schema", "--output", "schemas/hostlier.schema.json", "--json"}, "", Options{CWD: cwd, Client: &fakeClient{}})
	if err != nil {
		t.Fatalf("write schema failed: %v", err)
	}
	var receipt struct {
		Path  string `json:"path"`
		Bytes int    `json:"bytes"`
	}
	if err := json.Unmarshal([]byte(out), &receipt); err != nil {
		t.Fatalf("decode receipt: %v (%s)", err, out)
	}
	if receipt.Path != target || receipt.Bytes != len(hostlierschema.HostlierJSON) {
		t.Fatalf("unexpected receipt: %+v", receipt)
	}
	written, err := os.ReadFile(target)
	if err != nil || string(written) != string(hostlierschema.HostlierJSON) {
		t.Fatalf("written file mismatch: err=%v", err)
	}

	// Second write without --force must fail with CONFLICT.
	if _, err := invoke([]string{"schema", "--output", target}, "", Options{CWD: cwd, Client: &fakeClient{}}); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected conflict error without --force, got: %v", err)
	}

	// Overwrite succeeds with --force.
	if _, err := invoke([]string{"schema", "--output", target, "--force"}, "", Options{CWD: cwd, Client: &fakeClient{}}); err != nil {
		t.Fatalf("overwrite with --force failed: %v", err)
	}

	// Symlink targets are rejected even with --force.
	link := filepath.Join(cwd, "link.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := invoke([]string{"schema", "--output", link, "--force"}, "", Options{CWD: cwd, Client: &fakeClient{}}); err == nil {
		t.Fatal("expected symlink target to be rejected")
	}
}

func TestSchemaCommandRejectsInvalidFlagsAndPositionals(t *testing.T) {
	cwd := t.TempDir()
	for _, args := range [][]string{
		{"schema", "extra"},
		{"schema", "--force"},
		{"schema", "--server", "production"},
	} {
		if _, err := invoke(args, "", Options{CWD: cwd, Client: &fakeClient{}}); err == nil {
			t.Fatalf("expected error for %v", args)
		}
	}
}
