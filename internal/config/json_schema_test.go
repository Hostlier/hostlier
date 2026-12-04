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

	// Documents that pass both JSON Schema and full ReadProject (no local-only source.container/function/configs.file).
	validDocs := map[string]string{
		"service.json": `{
			"$schema": "https://raw.githubusercontent.com/Hostlier/hostlier/main/schema/hostlier.schema.json",
			"version": 2,
			"name": "analytics",
			"on": "mini-pc",
			"swarm": "core",
			"source": {"image": "ghcr.io/acme/analytics:1.0"},
			"endpoint": {"exposure": "public", "port": 3000, "route": "https://analytics.apps.example.com", "protocol": "http", "websocket": true, "streaming": true},
			"ingress": {"mode": "relay"},
			"resources": {"cpu": "0.5", "memory": "256Mi"},
			"access": {"mode": "invite", "invites": ["ada@example.com"], "sessionTTL": "168h", "clients": ["browser", "token"]},
			"dependencies": {
				"db": {"type": "postgres", "source": "provision", "storage": "2Gi", "backup": {"every": "24h", "retain": 7}}
			},
			"bindings": {"DATABASE_URL": "db.url"},
			"fused": {"grpcUrl": "https://engine.example.com", "engineUrl": "https://engine-api.example.com", "appId": "550e8400-e29b-41d4-a716-446655440000", "tokenSecret": "fused-token"},
			"cron": {
				"daily": {"schedule": "0 7 * * 1-5", "command": ["/app/analytics", "report"]},
				"ping": {"schedule": "*/5 * * * *", "http": {"method": "POST", "url": "https://api.example.com/sync"}},
				"sync": {"schedule": "0 * * * *", "workflow": {"package": "billing-sync", "input": {"mode": "incremental"}}}
			}
		}`,
		"service-multi-endpoint-policy.json": `{
			"$schema": "https://raw.githubusercontent.com/Hostlier/hostlier/main/schema/hostlier.schema.json",
			"version": 2,
			"name": "engine",
			"source": {"image": "ghcr.io/acme/engine:2.0"},
			"primaryEndpoint": "http",
			"endpoints": {
				"http": {
					"exposure": "public",
					"port": 8080,
					"route": "https://engine.apps.example.com",
					"protocol": "http",
					"streaming": true,
					"websocket": true,
					"httpVersions": ["h1", "h2"],
					"http": {
						"routes": {
							"health": {"path": "/health", "protocol": "http", "methods": ["GET"]},
							"mcp": {"path": "/mcp", "protocol": "streamable-http", "methods": ["GET", "POST", "DELETE"]},
							"ws": {"path": "/ws", "protocol": "websocket", "methods": ["GET"]}
						}
					}
				},
				"grpc": {
					"exposure": "public",
					"port": 50051,
					"route": "https://grpc.engine.apps.example.com",
					"protocol": "grpc",
					"idleTimeoutSeconds": 600,
					"grpc": {
						"services": {
							"engine.v1.EngineService": {
								"methods": {
									"Execute": {},
									"Stream": {"idleTimeoutSeconds": 3600}
								}
							}
						}
					}
				}
			},
			"health": {"path": "/health"},
			"access": {"mode": "invite", "invites": ["ops@example.com"], "clients": ["browser", "token"]},
			"configs": {
				"app-cfg": {"mount": "/app/config.yaml", "content": "mode: prod\n", "mode": 292}
			},
			"volumes": {
				"data": {"mount": "/app/data", "size": "2Gi", "backup": {"every": "24h", "retain": 7}}
			},
			"binds": {
				"certs": {"source": "/srv/certs", "mount": "/app/certs", "readOnly": true}
			},
			"networks": {
				"mesh": {"internal": false, "aliases": ["engine"], "peers": {"engine": "engine", "worker": "bg-worker"}}
			},
			"sidecars": {
				"cache": {
					"source": {"image": "redis:7.4-alpine"},
					"endpoint": {"exposure": "loopback", "port": 6379},
					"health": {"exec": ["redis-cli", "ping"], "timeoutSeconds": 30},
					"resources": {"cpu": "0.25", "memory": "128Mi"}
				}
			}
		}`,
		"worker-confined.json": `{
			"$schema": "https://raw.githubusercontent.com/Hostlier/hostlier/main/schema/hostlier.schema.json",
			"version": 2,
			"name": "sandbox-worker",
			"workload": "worker",
			"source": {"image": "ghcr.io/acme/worker:1.0"},
			"endpoint": {"exposure": "none"},
			"health": {"exec": ["/app/worker", "health"]},
			"command": ["/app/worker"],
			"args": ["run"],
			"shutdown": {"graceSeconds": 30},
			"resources": {"cpu": "1", "memory": "512Mi"},
			"security": {
				"runAsUser": 1000,
				"runAsGroup": 1000,
				"readOnlyRootFilesystem": true,
				"noNewPrivileges": true,
				"noSwap": true,
				"dropCapabilities": ["ALL"],
				"pidsLimit": 512,
				"tmpfs": {"/tmp": {"size": "256Mi", "mode": 1023}}
			}
		}`,
		"service-v1-hpa.json": `{
			"$schema": "https://raw.githubusercontent.com/Hostlier/hostlier/main/schema/hostlier.schema.json",
			"version": 1,
			"name": "legacy-api",
			"image": "ghcr.io/acme/api:1.0",
			"port": 8080,
			"route": "https://legacy.apps.example.com",
			"replicas": 2,
			"requests": {"cpu": "0.25", "memory": "256Mi"},
			"resources": {"cpu": "1", "memory": "512Mi"},
			"autoscaling": {"minReplicas": 2, "maxReplicas": 8, "cpuTargetPercent": 70}
		}`,
		"function-image.json": `{
			"$schema": "https://raw.githubusercontent.com/Hostlier/hostlier/main/schema/hostlier.schema.json",
			"version": 2,
			"kind": "function",
			"name": "resize-image",
			"source": {"image": "ghcr.io/acme/resize:1.0"},
			"endpoint": {"exposure": "public", "route": "https://api.apps.example.com/fn/resize"},
			"auth": {"mode": "bearer", "secret": "secret://fn-resize-token"},
			"access": {"mode": "invite", "invites": ["ada@example.com"], "clients": ["token"]},
			"idleTimeout": "5m",
			"timeoutSeconds": 30,
			"schedule": "*/15 * * * *",
			"timeZone": "Etc/UTC",
			"requests": {"cpu": "0.25", "memory": "128Mi"},
			"resources": {"cpu": "0.5", "memory": "256Mi"}
		}`,
		"workflow-app.json": `{
			"$schema": "https://raw.githubusercontent.com/Hostlier/hostlier/main/schema/hostlier.schema.json",
			"version": 2,
			"kind": "workflow",
			"name": "invoice-sync",
			"source": {"workflow": {"package": "invoice-sync-wf", "input": {"mode": "incremental"}, "timeoutSeconds": 1800}},
			"schedule": "0 * * * *",
			"timeZone": "Etc/UTC",
			"api": {
				"route": "https://workflows.apps.example.com/invoice-sync",
				"auth": {"mode": "bearer", "secret": "secret://wf-token"},
				"syncWaitSeconds": 15,
				"allowSignals": true,
				"allowCancel": true
			},
			"access": {"mode": "invite", "invites": ["ops@example.com"], "clients": ["token"]}
		}`,
		"container-cron.json": `{
			"$schema": "https://raw.githubusercontent.com/Hostlier/hostlier/main/schema/hostlier.schema.json",
			"version": 2,
			"kind": "cron",
			"name": "nightly-batch",
			"schedule": "0 2 * * *",
			"timeZone": "Etc/UTC",
			"source": {"image": "ghcr.io/acme/batch:1.0"},
			"command": ["/app/batch", "run"],
			"resources": {"cpu": "0.5", "memory": "256Mi"}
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
		"memory.json": `{
			"$schema": "https://raw.githubusercontent.com/Hostlier/hostlier/main/schema/hostlier.schema.json",
			"version": 3,
			"kind": "memory",
			"name": "team-files",
			"exports": {
				"shared": {"path": "/srv/team-files", "protocols": ["webdav", "s3"], "readOnly": false}
			}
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

	// Local-artifact documents (source.function, source.container) validate via JSON Schema and ValidateInput.
	validLocalDocs := map[string]string{
		"function-go.json": `{
			"$schema": "https://raw.githubusercontent.com/Hostlier/hostlier/main/schema/hostlier.schema.json",
			"version": 2,
			"kind": "function",
			"name": "stripe-hook",
			"source": {"function": {"runtime": "go", "entry": "./cmd/hook", "architecture": "amd64"}},
			"endpoint": {"exposure": "public", "route": "https://api.apps.example.com/fn/stripe"},
			"auth": {"mode": "hmac", "secret": "secret://stripe-secret", "header": "Stripe-Signature"},
			"idleTimeout": "5m"
		}`,
		"service-local-build.json": `{
			"$schema": "https://raw.githubusercontent.com/Hostlier/hostlier/main/schema/hostlier.schema.json",
			"version": 2,
			"name": "web-local",
			"vars": {"TAG": "latest", "WORKERS": {"type": "int", "default": 2}},
			"source": {"container": {"context": ".", "dockerfile": "Dockerfile", "architecture": "amd64"}},
			"endpoint": {"exposure": "public", "port": 3000, "route": "https://web.apps.example.com"}
		}`,
	}
	for name, body := range validLocalDocs {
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
		proj, err := ReadProjectInput(file)
		if err != nil {
			t.Fatalf("ReadProjectInput(%s) failed: %v", name, err)
		}
		if err := ValidateInput(proj); err != nil {
			t.Fatalf("ValidateInput(%s) failed: %v", name, err)
		}
	}

	// Schema must reject mixed cron targets, unknown fields, wrong casing, and invalid kinds/protocols.
	for _, invalidDoc := range []string{
		`{"version":2,"kind":"cron","name":"bad","schedule":"@hourly","http":{"url":"https://a.test"},"command":["/bin/true"]}`,
		`{"version":2,"name":"bad","source":{"image":"nginx:1"},"unknownKey":123}`,
		`{"version":2,"name":"bad","source":{"image":"nginx:1"},"endpoint":{"exposure":"public","port":80,"webSocket":true}}`,
		`{"version":2,"name":"bad","source":{"image":"nginx:1"},"endpoint":{"exposure":"public","port":80,"protocol":"tcp"}}`,
		`{"version":2,"kind":"service","name":"bad","source":{"image":"nginx:1"}}`,
		`{"version":1,"name":"bad","image":"nginx:1","port":80,"binds":{"a":{"source":"/srv/a","mount":"/a"}}}`,
		`{"version":2,"kind":"function","name":"bad","source":{"function":{"runtime":"python","entry":"app.py"}}}`,
		`{"version":2,"kind":"workflow","name":"bad","source":{"image":"nginx:1"}}`,
		`{"version":2,"name":"bad","on":"BAD_HOST","source":{"image":"nginx:1"}}`,
		`{"version":2,"name":"bad","on":"identity","source":{"image":"nginx:1"}}`,
		`{"version":3,"kind":"memory","name":"bad","on":"mini-pc","exports":{"shared":{"path":"/srv/a","protocols":["webdav"]}}}`,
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
