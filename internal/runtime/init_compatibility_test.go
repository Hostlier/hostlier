package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	goruntime "runtime"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"hostlier/internal/artifact"
	"hostlier/internal/cli"
	"hostlier/internal/config"
	"hostlier/internal/model"
)

// initRuntimeProjects exercises the real initializer before passing its desired models through image preparation.
func initRuntimeProjects(t *testing.T) (model.Project, model.Project) {
	t.Helper()
	root := t.TempDir()
	compose := `services:
  web:
    build: .
    ports: ['8080:8080']
    cpus: 0.5
    mem_limit: 128m
    stop_grace_period: 45s
    depends_on: [cache, db]
    environment:
      NODE_ENV: production
      API_TOKEN: source-token-must-not-ship
  cache:
    image: redis:7
    entrypoint: redis-server
    command: '--appendonly yes --save ""'
    environment:
      CACHE_TOKEN: source-cache-token
    volumes: [cache-data:/data]
  db:
    image: postgres:17
    environment:
      POSTGRES_PASSWORD: source-password-must-not-ship
    volumes: [db-data:/var/lib/postgresql/data]
volumes:
  cache-data: {}
  db-data: {}
`
	// The initializer reads authored inputs but never builds or runs their Docker instructions.
	for path, data := range map[string]string{"compose.yaml": compose, "Dockerfile": "FROM node:24\nEXPOSE 8080\nCMD [\"node\",\"server.mjs\"]\n"} {
		// Keep the source fixture independent of any running engine or cluster.
		if err := os.WriteFile(filepath.Join(root, path), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var output bytes.Buffer
	err := cli.RunWithOptions(context.Background(), []string{"init", "--service", "web", "--dependencies", "cache=sidecar,db=app", "--architecture", goruntime.GOARCH}, strings.NewReader(""), &output, io.Discard, cli.Options{CWD: root, Home: t.TempDir()})
	// Backend coverage starts from successful real generated YAML, not a hand-authored approximation.
	if err != nil {
		t.Fatal(err)
	}
	web := readInitRuntimeProject(t, filepath.Join(root, ".hostlier"))
	db := readInitRuntimeProject(t, filepath.Join(root, ".hostlier.db"))
	// Container packaging must be selected before a prepared image replaces the local source contract.
	if web.Source.Container == nil {
		t.Fatal("initializer lost local source")
	}
	web.Source = &model.Source{Image: initRuntimeArchive(t).Image}
	return normalizeInitRuntimeProject(t, web), normalizeInitRuntimeProject(t, db)
}

// readInitRuntimeProject verifies stored secret references survive the initializer's on-disk serialization.
func readInitRuntimeProject(t *testing.T, path string) model.Project {
	t.Helper()
	input, err := config.ReadProjectSources(path, "")
	// Source secret values must not become local upload requests when generated YAML is consumed.
	if err != nil || len(input.Secrets) != 0 {
		t.Fatal("generated config imported literal secrets", err)
	}
	// Both backend inputs must satisfy the same desired-state contract before artifact preparation.
	if err = config.ValidateInput(input.Project); err != nil {
		t.Fatal(err)
	}
	return input.Project
}

// initRuntimeArchive prepares a genuine Linux image transport while preserving a custom application launcher.
func initRuntimeArchive(t *testing.T) artifact.Result {
	t.Helper()
	image, err := mutate.ConfigFile(empty.Image, &v1.ConfigFile{OS: "linux", Architecture: goruntime.GOARCH, Config: v1.Config{User: "node", Cmd: []string{"node", "custom-server.mjs"}}})
	// A real image config is required to prove portable archive normalization.
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "custom-app.tar")
	tag, _ := name.NewTag("local/custom-app:test")
	// This models Docker save after a custom recipe build without executing app code or Docker.
	if err = tarball.WriteToFile(path, tag, image); err != nil {
		t.Fatal(err)
	}
	result, err := artifact.PrepareContainer(t.TempDir(), path, goruntime.GOARCH)
	// Both runtimes consume the same prepared immutable archive receipt.
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := artifact.ContainerImage(result.Path, goruntime.GOARCH)
	// Preparation must retain a readable image for the runtime's verified import path.
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := prepared.ConfigFile()
	// Hostlier must never substitute a framework entrypoint for a custom container launcher.
	if err != nil || !reflect.DeepEqual(metadata.Config.Cmd, []string{"node", "custom-server.mjs"}) {
		t.Fatal("custom launcher changed", err)
	}
	return result
}

// normalizeInitRuntimeProject supplies the immutable registry identities normally resolved by controller planning.
func normalizeInitRuntimeProject(t *testing.T, p model.Project) model.Project {
	t.Helper()
	// Locally prepared images are already immutable and use the same representation in both backends.
	if !artifact.IsImage(p.Source.Image) {
		p.Source.Image += "@sha256:" + strings.Repeat("a", 64)
	}
	// Each sidecar has its own image identity rather than borrowing the primary's archive.
	for key, member := range p.Sidecars {
		member.Source.Image += "@sha256:" + strings.Repeat("b", 64)
		p.Sidecars[key] = member
	}
	result, err := config.ValidateProject(p)
	// Runtime renderers receive exactly the normalized project contract used after approval.
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// initManifest selects an actual rendered object while failing clearly for omitted backend capabilities.
func initManifest(t *testing.T, items []map[string]any, kind string) map[string]any {
	t.Helper()
	// Manifest order is significant for policy installation but not object lookup.
	for _, item := range items {
		// Require a rendered object rather than accepting an empty capability set.
		if item["kind"] == kind {
			return item
		}
	} // Select one required rendered object.
	t.Fatalf("missing %s", kind)
	return nil
}

// TestInitGeneratedK3sCompatibility renders generated topology with native sidecars, private access and prepared images.
func TestInitGeneratedK3sCompatibility(t *testing.T) {
	web, db := initRuntimeProjects(t)
	adapter, err := New(Options{Type: "k3s", StateDir: t.TempDir()})
	// Rendering requires no live Kubernetes cluster or privileged command.
	if err != nil {
		t.Fatal(err)
	}
	k := adapter.(*K3s)
	manifests, err := k.K3sManifests(web, model.DeployContext{OperationID: "init-web", Secrets: map[string]string{"API_TOKEN": "resolved-web", "cache/CACHE_TOKEN": "resolved-cache"}})
	// A generated public app and selected cache must render as one native pod group.
	if err != nil {
		t.Fatal(err)
	}
	assertInitK3sPod(t, web, manifests)
	private, err := k.K3sManifests(db, model.DeployContext{OperationID: "init-db", Secrets: map[string]string{"POSTGRES_PASSWORD": "resolved-db"}})
	// Separate private apps use the same renderer with their own namespace and persistence.
	if err != nil {
		t.Fatal(err)
	}
	assertInitK3sPrivate(t, k, db, private)
}

// assertInitK3sPod verifies that generated app and sidecar settings remain scoped in the rendered pod.
func assertInitK3sPod(t *testing.T, web model.Project, manifests []map[string]any) {
	t.Helper()
	pod := initManifest(t, manifests, "Deployment")["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	primary := pod["containers"].([]any)[0].(map[string]any)
	// Prepared custom-build archives must use the verified local image without registry fallback.
	if primary["image"] != artifact.RuntimeImage(web.Image) || primary["imagePullPolicy"] != "Never" {
		t.Fatal(primary)
	}
	members := pod["initContainers"].([]any)
	// The chosen sidecar shares the pod lifecycle but retains its own readiness and image.
	if len(members) != 1 {
		t.Fatal(members)
	}
	cache := members[0].(map[string]any)
	assertInitK3sComposeOptions(t, pod, primary, cache)
	// The persistent cache must participate in native sidecar startup ordering.
	if cache["restartPolicy"] != "Always" || cache["startupProbe"] == nil || len(cache["volumeMounts"].([]any)) != 1 {
		t.Fatal(cache)
	} // Persistent native sidecars must be ready before the app starts.
	primaryJSON, _ := json.Marshal(primary)
	cacheJSON, _ := json.Marshal(cache)
	// Secret references stay component-qualified and do not leak sibling credentials.
	if !strings.Contains(string(primaryJSON), `"key":"API_TOKEN"`) || strings.Contains(string(primaryJSON), "cache.CACHE_TOKEN") {
		t.Fatal("primary secret scope changed")
	}
	// Member-scoped Kubernetes secret keys must not collapse into the primary scope.
	if !strings.Contains(string(cacheJSON), `"key":"cache.CACHE_TOKEN"`) {
		t.Fatal("sidecar secret scope changed")
	} // Sidecar references use Kubernetes-safe component keys.
	initManifest(t, manifests, "PersistentVolumeClaim")
}

// assertInitK3sComposeOptions verifies converted process and allocation settings reach the real pod renderer.
func assertInitK3sComposeOptions(t *testing.T, pod, primary, cache map[string]any) {
	t.Helper()
	limits := primary["resources"].(map[string]any)["limits"]
	// K3s allocates the exact imported limits and the group's combined termination budget.
	if !reflect.DeepEqual(limits, &model.Limits{CPU: "0.5", Memory: "131072Ki"}) || pod["terminationGracePeriodSeconds"] != 55 {
		t.Fatal("Compose resource or shutdown settings changed", limits, pod["terminationGracePeriodSeconds"])
	}
	// Quoted empty arguments must reach a sidecar without being dropped by serialization.
	if !reflect.DeepEqual(cache["command"], []string{"redis-server"}) || !reflect.DeepEqual(cache["args"], []string{"--appendonly", "yes", "--save", ""}) {
		t.Fatal("Compose sidecar process changed", cache)
	}
}

// assertInitK3sPrivate verifies generated dependency consumers constrain cluster ingress and retain database storage.
func assertInitK3sPrivate(t *testing.T, k *K3s, db model.Project, manifests []map[string]any) {
	t.Helper()
	policy := initManifest(t, manifests, "NetworkPolicy")["spec"].(map[string]any)
	ingress := policy["ingress"].([]any)
	// A separate app is private to the selected consumer, never exposed cluster-wide.
	if len(ingress) != 2 {
		t.Fatal(ingress)
	}
	expected := map[string]any{"from": []any{k.namespacePeer("web")}, "ports": []any{map[string]any{"protocol": "TCP", "port": db.Port}}}
	// Private endpoint grants remain present alongside Compose shared-network access.
	if !reflect.DeepEqual(ingress[0], expected) {
		t.Fatal(ingress)
	} // Preserve the exact consumer and database listener.
	// The shared Compose bridge also authorizes all ports from the same owning application.
	if !reflect.DeepEqual(ingress[1], map[string]any{"from": []any{k.namespacePeer("web")}}) {
		t.Fatal(ingress)
	}
	deployment := initManifest(t, manifests, "Deployment")
	raw, _ := json.Marshal(deployment)
	// Database exec readiness and mount paths survive without requiring a Node runtime inside its image.
	if !strings.Contains(string(raw), "pg_isready") || !strings.Contains(string(raw), "/var/lib/postgresql/data") {
		t.Fatal(string(raw))
	}
	initManifest(t, manifests, "PersistentVolumeClaim")
}

