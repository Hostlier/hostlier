package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"hostlier/internal/cli"
	"hostlier/internal/model"
	"io"
	"net/http"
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
	if err := os.WriteFile(filepath.Join(root, "compose.yaml"), []byte(document), 0600); err != nil { // Inputs stay independent of a Docker daemon or cluster.
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := cli.RunWithOptions(context.Background(), []string{"init", "--compose", "compose.yaml", "--bind-root", "/srv/demo"}, strings.NewReader(""), &out, io.Discard, cli.Options{CWD: root, Home: t.TempDir()})
	if err != nil { // Runtime coverage starts with validated generated configuration.
		t.Fatal(err)
	}
	return normalizeInitRuntimeProject(t, readInitRuntimeProject(t, filepath.Join(root, ".hostlier.cache")))
}

// TestComposeRuntimeBindsAndIsolation verifies the actual Docker requests and Kubernetes pod/network objects.
func TestComposeRuntimeBindsAndIsolation(t *testing.T) {
	p := composeRuntimeFixture(t)
	capture := &initDockerCapture{}
	r := &Runtime{owner: "fixture", options: Options{StateDir: t.TempDir()}, docker: &http.Client{Transport: sidecarTransport(capture.request)}}
	d := &dockerDeployment{runtime: r, ctx: context.Background(), spec: p, name: p.Name, anchor: "candidate"}
	if err := d.prepareVolumes(); err != nil { // Even the infrastructure bridge must be internal to prevent an alternate default route.
		t.Fatal(err)
	}
	endpoints := map[string]any{}
	if err := d.groupNetworks(endpoints); err != nil { // Only declared shared networks enter the candidate namespace.
		t.Fatal(err)
	}
	if _, err := d.createMember("", p, d.mounts); err != nil { // Imported server paths must reach the real container builder.
		t.Fatal(err)
	}
	assertComposeDockerRequests(t, capture.bodies, endpoints)
	adapter, err := New(Options{Type: "k3s", StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	k := adapter.(*K3s)
	objects, err := k.K3sManifests(p, model.DeployContext{OperationID: "candidate"})
	if err != nil { // Rendering remains independent of the existing paths on the eventual server.
		t.Fatal(err)
	}
	assertComposeK3sObjects(t, k, p, objects)
}

// assertComposeDockerRequests checks network policy and mount capabilities independently of incidental request ordering.
func assertComposeDockerRequests(t *testing.T, bodies []map[string]any, endpoints map[string]any) {
	t.Helper()
	networks := 0
	for _, body := range bodies { // Both own and shared bridges must enforce the same internal-only routing decision.
		if body["fixturePath"] == "/networks/create" {
			networks++
			if body["Internal"] != true || body["Driver"] != "bridge" {
				t.Fatal("internal policy was weakened", body)
			}
		}
		if body["fixturePath"] == "/containers/create" { // Structured bind mounts never request creation of missing server paths.
			mounts := body["HostConfig"].(map[string]any)["Mounts"].([]any)
			mount := mounts[0].(map[string]any)
			if len(mounts) != 1 || mount["Type"] != "bind" || mount["Source"] != "/srv/demo/data" || mount["Target"] != "/data" || mount["ReadOnly"] != true {
				t.Fatal("server bind changed", mounts)
			}
		}
	}
	if networks != 2 || len(endpoints) != 1 || endpoints["hostlier-shared-fixture-demo-backend"] == nil { // Candidate attachments contain no early DNS aliases.
		t.Fatal("network membership changed", endpoints)
	}
}

// assertComposeK3sObjects checks all-port peer access, blocked Internet routing, DNS, and node mount semantics.
func assertComposeK3sObjects(t *testing.T, k *K3s, p model.Project, objects []map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(objects)
	for _, want := range []string{`"hostPath":{"path":"/srv/demo/data"}`, `"readOnly":true`, `"mountPath":"/data"`, k.namespace("app")} { // No local source content is embedded in cluster objects.
		if !strings.Contains(string(raw), want) {
			t.Fatal("missing runtime capability", want)
		}
	}
	policy := initManifest(t, objects, "NetworkPolicy")["spec"].(map[string]any)
	policyJSON, _ := json.Marshal(policy)
	if strings.Contains(string(policyJSON), "ipBlock") || !reflect.DeepEqual(policy["ingress"], []any{map[string]any{"from": []any{k.namespacePeer("app")}}}) { // Internal peers have bridge connectivity without Internet egress.
		t.Fatal("internal isolation changed", policy)
	}
	services, err := k.networkServices(p, "app-ready")
	if err != nil || len(services) != 4 { // The common app alias is available alongside cache, kv and the headless peer service.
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
	if !strings.Contains(string(data), "ipBlock") { // One ordinary membership permits Internet access as in Compose.
		t.Fatal("mixed networks lost their default route")
	}
}

// TestComposeDockerNetworkOwnership rejects matching names with foreign ownership or different isolation settings.
func TestComposeDockerNetworkOwnership(t *testing.T) {
	for _, mode := range []string{"match", "foreign", "external", "driver"} {
		t.Run(mode, func(t *testing.T) { // Immutable network policy must be checked before any mutation.
			r := &Runtime{owner: "fixture"}
			labels := r.labels("")
			labels["io.hostlier.network"] = "demo"
			if mode == "foreign" {
				labels["io.hostlier.owner"] = "someone-else"
			}
			driver := "bridge"
			if mode == "driver" {
				driver = "overlay"
			}
			r.docker = &http.Client{Transport: sidecarTransport(func(request *http.Request) (*http.Response, error) {
				if request.Method != "GET" { // Existing mismatched bridges must never be recreated or adopted.
					t.Fatal("unexpected mutation")
				}
				return sidecarResponse(map[string]any{"Labels": labels, "Driver": driver, "Internal": mode != "external"})
			})}
			_, err := r.ensureSharedNetwork(context.Background(), "demo", true)
			if (err == nil) != (mode == "match") {
				t.Fatal("incorrect ownership or policy decision", err)
			}
		})
	}
}

// TestComposeDockerAliasRollback restores the previous namespace's literal aliases after candidate publication fails.
func TestComposeDockerAliasRollback(t *testing.T) {
	p := composeRuntimeFixture(t)
	r := &Runtime{owner: "fixture"}
	mutations := []map[string]any{}
	r.docker = &http.Client{Transport: sidecarTransport(func(request *http.Request) (*http.Response, error) {
		if request.Method == "GET" { // All retained IDs and bridges are independently inspected for ownership.
			if strings.Contains(request.URL.Path, "/containers/") {
				return sidecarResponse(map[string]any{"Id": "owned", "Config": map[string]any{"Labels": r.labels(p.Name)}})
			}
			labels := r.labels("")
			labels["io.hostlier.network"] = "demo-backend"
			return sidecarResponse(map[string]any{"Labels": labels, "Driver": "bridge", "Internal": true})
		}
		var body map[string]any
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil { // Connection requests must contain the literal alias set.
			return nil, err
		}
		body["path"] = request.URL.Path
		mutations = append(mutations, body)
		return sidecarResponse(map[string]any{})
	})}
	d := &dockerDeployment{runtime: r, ctx: context.Background(), spec: p, anchor: "new", old: appRecord{Anchor: "old", Spec: p}}
	if err := d.sharedAliases(); err != nil { // Publication withdraws the previous namespace before connecting the ready candidate.
		t.Fatal(err)
	}
	if err := r.publishSharedAliases(context.Background(), p, "old"); err != nil { // Rollback uses the same verified publication path with the retained revision.
		t.Fatal(err)
	}
	if len(mutations) != 5 || mutations[0]["Container"] != "old" || mutations[2]["Container"] != "new" || mutations[4]["Container"] != "old" {
		t.Fatal("unexpected alias cutover", mutations)
	}
	aliases := mutations[4]["EndpointConfig"].(map[string]any)["Aliases"]
	if !reflect.DeepEqual(aliases, []any{"cache", "kv"}) { // Source service names and network aliases both survive rollback.
		t.Fatal("rollback lost aliases", aliases)
	}
}

// TestComposeK3sBindExistence prevents Kubernetes from creating absent host directories as a side effect.
func TestComposeK3sBindExistence(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "config")
	if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil { // Both supported source types must have actual server filesystem evidence.
		t.Fatal(err)
	}
	for source, expected := range map[string]string{root: "Directory", file: "File", filepath.Join(root, "missing"): ""} { // Missing paths remain missing after validation.
		host := map[string]any{"path": source}
		err := resolveK3sBindType(host)
		if expected == "" { // A noncreating source check must fail before any workload mutation.
			if err == nil {
				t.Fatal("missing host path accepted")
			}
			continue
		}
		if err != nil || host["type"] != expected { // Neither supported type may use Kubernetes' create variants.
			t.Fatal("incorrect host path type", host, err)
		}
	}
}

// TestComposeK3sNetworkDNSValidation reports incompatible names instead of silently changing service discovery.
func TestComposeK3sNetworkDNSValidation(t *testing.T) {
	for _, alias := range []string{"app", "db", "data_store", "UPPER", "hostlier-peer", "hostlier-endpoint"} { // Common app aliases are supported, while runtime-owned names are reserved for foreign peers.
		p := model.Project{Name: "cache", Networks: map[string]model.Network{"backend": {Peers: map[string]string{alias: "other"}}}}
		_, err := sharedDNSAliases(p)
		if (err == nil) != (alias == "app" || alias == "db") {
			t.Fatal("unexpected DNS compatibility", alias, err)
		}
	}
}
