package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"hostlier/internal/cli"
	"hostlier/internal/model"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// composeRuntimeFixture converts an internal bridge and existing server paths through the real CLI.
func composeRuntimeFixture(t *testing.T) model.Project {
	t.Helper()
	root := t.TempDir()
	document := "name: demo\nservices:\n  cache:\n    image: redis:7\n    volumes: ['./data:/data:ro']\n    networks: {backend: {aliases: [kv]}}\n  app:\n    image: redis:7\n    networks: [backend]\nnetworks: {backend: {internal: true}}\n"
	if err := os.WriteFile(filepath.Join(root, "compose.yaml"), []byte(document), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := cli.RunWithOptions(context.Background(), []string{"init", "--compose", "compose.yaml", "--bind-root", "/srv/demo"}, strings.NewReader(""), &out, io.Discard, cli.Options{CWD: root, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return normalizeInitRuntimeProject(t, readInitRuntimeProject(t, filepath.Join(root, ".hostlier.cache")))
}

// TestComposeRuntimeBindsAndIsolation verifies Kubernetes pod/network objects for Compose imports.
func TestComposeRuntimeBindsAndIsolation(t *testing.T) {
	p := composeRuntimeFixture(t)
	adapter, err := New(Options{Type: "k3s", StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	k := adapter.(*K3s)
	objects, err := k.K3sManifests(p, model.DeployContext{OperationID: "candidate"})
	if err != nil {
		t.Fatal(err)
	}
	assertComposeK3sObjects(t, k, p, objects)
}

// assertComposeK3sObjects checks all-port peer access, blocked Internet routing, DNS, and node mount semantics.
func assertComposeK3sObjects(t *testing.T, k *K3s, p model.Project, objects []map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(objects)
	for _, want := range []string{`"hostPath":{"path":"/srv/demo/data"}`, `"readOnly":true`, `"mountPath":"/data"`, k.namespace("app")} {
		if !strings.Contains(string(raw), want) {
			t.Fatal("missing runtime capability", want)
		}
	}
	policy := initManifest(t, objects, "NetworkPolicy")["spec"].(map[string]any)
	policyJSON, _ := json.Marshal(policy)
	if strings.Contains(string(policyJSON), "ipBlock") || !reflect.DeepEqual(policy["ingress"], []any{map[string]any{"from": []any{k.namespacePeer("app")}}}) {
		t.Fatal("internal isolation changed", policy)
	}
	services, err := k.networkServices(p, "app-ready")
	if err != nil || len(services) != 4 {
		t.Fatal("DNS services missing", services, err)
	}
	data, _ := json.Marshal(services)
	if !strings.Contains(string(data), `"clusterIP":"None"`) || !strings.Contains(string(data), "hostlier-peer."+k.namespace("app")+".svc.cluster.local") || !strings.Contains(string(data), `"io.hostlier.version":"app-ready"`) {
		t.Fatal("DNS did not target the ready peer revision")
	}
	p.Networks["public"] = model.Network{Aliases: []string{"cache"}, Peers: map[string]string{"cache": "cache"}}
	policyObject, _ := k.isolationPolicy(p, nil)
	k.extendGroupPolicy(p, nil, policyObject)
	data, _ = json.Marshal(policyObject)
	if !strings.Contains(string(data), "ipBlock") {
		t.Fatal("mixed networks lost their default route")
	}
}

// TestComposeK3sBindExistence prevents Kubernetes from creating absent host directories as a side effect.
func TestComposeK3sBindExistence(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "config")
	if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	for source, expected := range map[string]string{root: "Directory", file: "File", filepath.Join(root, "missing"): ""} {
		host := map[string]any{"path": source}
		err := resolveK3sBindType(host)
		if expected == "" {
			if err == nil {
				t.Fatal("missing host path accepted")
			}
			continue
		}
		if err != nil || host["type"] != expected {
			t.Fatal("incorrect host path type", host, err)
		}
	}
}

// TestComposeK3sNetworkDNSValidation reports incompatible names instead of silently changing service discovery.
func TestComposeK3sNetworkDNSValidation(t *testing.T) {
	for _, alias := range []string{"app", "db", "data_store", "UPPER", "hostlier-peer", "hostlier-endpoint"} {
		p := model.Project{Name: "cache", Networks: map[string]model.Network{"backend": {Peers: map[string]string{alias: "other"}}}}
		_, err := sharedDNSAliases(p)
		if (err == nil) != (alias == "app" || alias == "db") {
			t.Fatal("unexpected DNS compatibility", alias, err)
		}
	}
}
