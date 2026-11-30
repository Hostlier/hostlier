package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v5"
)

// TestHostlierJSONSchemaAndJSONManifestDecoding verifies schema/hostlier.schema.json and $schema stripping.
func TestHostlierJSONSchemaAndJSONManifestDecoding(t *testing.T) {
	schemaPath := filepath.Join("..", "..", "schema", "hostlier.schema.json")
	schema, err := jsonschema.Compile(schemaPath)
	if err != nil {
		t.Fatalf("compile hostlier.schema.json: %v", err)
	}

	validDocs := map[string]string{
		"service.json": `{
			"$schema": "https://raw.githubusercontent.com/Hostlier/hostlier/main/schema/hostlier.schema.json",
			"version": 2,
			"name": "analytics",
			"source": {"image": "ghcr.io/acme/analytics:1.0"},
			"endpoint": {"exposure": "public", "port": 3000, "route": "https://analytics.apps.example.com"},
			"resources": {"cpu": "0.5", "memory": "256Mi"},
			"cron": {
				"daily": {"schedule": "0 7 * * 1-5", "command": ["/app/analytics", "report"]},
				"ping": {"schedule": "*/5 * * * *", "http": {"method": "POST", "url": "https://api.example.com/sync"}},
				"sync": {"schedule": "0 * * * *", "workflow": {"package": "billing-sync", "input": {"mode": "incremental"}}}
			}
		}`,
		"http-cron.json": `{
			"$schema": "https://raw.githubusercontent.com/Hostlier/hostlier/main/schema/hostlier.schema.json",
			"version": 2,
			"kind": "cron",
			"name": "ping-api",
			"schedule": "*/5 * * * *",
			"http": {"method": "POST", "url": "https://api.example.com/hook", "timeoutSeconds": 30}
		}`,
		"wf-cron.json": `{
			"$schema": "https://raw.githubusercontent.com/Hostlier/hostlier/main/schema/hostlier.schema.json",
			"version": 2,
			"kind": "cron",
			"name": "sync-billing",
			"schedule": "0 * * * *",
			"source": {"workflow": {"package": "billing-sync", "input": {"mode": "incremental"}, "timeoutSeconds": 900}}
		}`,
	}

	dir := t.TempDir()
	for name, body := range validDocs {
		var raw any
		if err := json.Unmarshal([]byte(body), &raw); err != nil {
			t.Fatalf("%s invalid JSON: %v", name, err)
		}
		if err := schema.Validate(raw); err != nil {
			t.Fatalf("%s failed JSON Schema validation: %v", name, err)
		}
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadProject(file); err != nil {
			t.Fatalf("ReadProject(%s) failed: %v", name, err)
		}
	}

	// Schema must reject mixed cron targets and unknown fields.
	for _, invalidDoc := range []string{
		`{"version":2,"kind":"cron","name":"bad","schedule":"@hourly","http":{"url":"https://a.test"},"command":["/bin/true"]}`,
		`{"version":2,"name":"bad","source":{"image":"nginx:1"},"unknownKey":123}`,
	} {
		var raw any
		_ = json.Unmarshal([]byte(invalidDoc), &raw)
		if err := schema.Validate(raw); err == nil {
			t.Fatalf("expected JSON Schema to reject: %s", invalidDoc)
		}
	}

	// Non-JSON YAML syntax in a .json file must fail DecodeJSON.
	badJSON := filepath.Join(dir, "yaml-in-json.json")
	if err := os.WriteFile(badJSON, []byte("version: 2\nname: demo\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadProject(badJSON); err == nil {
		t.Fatal("expected non-JSON YAML inside .json file to be rejected")
	}

	// Non-string $schema must be rejected rather than silently stripped.
	badSchema := filepath.Join(dir, "bad-schema.json")
	if err := os.WriteFile(badSchema, []byte(`{"$schema": 123, "version": 2, "kind": "cron", "name": "ping", "schedule": "@hourly", "http": {"url": "https://api.example.com"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadProject(badSchema); err == nil {
		t.Fatal("expected non-string $schema to be rejected")
	}
}
