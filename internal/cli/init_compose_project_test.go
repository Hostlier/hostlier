package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const composeWholeProjectFixture = `services:
  web_api:
    image: nginx:1.28
    ports: ['8080:8080']
    depends_on: [data_store, cache]
    environment: {TOKEN: private-compose-value}
  admin_ui:
    image: nginx:1.28
    ports: ['9090:9090']
    depends_on: [data_store]
  data_store:
    image: postgres:17
    volumes: [db_data:/var/lib/postgresql/data]
  cache:
    image: redis:7
    depends_on: [data_store]
  unrelated:
    image: redis:7
volumes:
  db_data: {}
`

// TestComposeWholeProjectDefaults converts disconnected components and shared dependencies without selection flags.
func TestComposeWholeProjectDefaults(t *testing.T) {
	cases := [][]string{{"--compose", "compose.yaml"}, {"--detect"}, {"--compose", "compose.yaml", "--dependencies", "apps"}}
	// Explicit and auto-detected Compose inputs share the same whole-document default.
	for i, flags := range cases {
		root := initFixture(t, map[string]string{"compose.yaml": composeWholeProjectFixture, ".hostlier": "existing config stays intact\n"})
		options := initOptions(t, root)
		// Exercise both headless conversion and interactive runs without any selection prompt.
		if i > 0 {
			// Any prompt indicates a regression to requiring service or dependency selection.
			options.Prompt = func(question string, _ bool) (string, error) {
				t.Fatal("unexpected Compose prompt", question)
				return "", nil
			}
		}
		before := initTree(t, root)
		args := append([]string{"init"}, flags...)
		preview, err := invoke(append(args, "--dry-run", "--json"), "", options)
		// Previewing the entire document cannot copy private values or change existing files.
		if err != nil || strings.Contains(preview, "private-compose-value") || !reflect.DeepEqual(before, initTree(t, root)) {
			t.Fatal("unsafe whole-project preview", err)
		}
		assertComposeWholePreview(t, preview)
		// Writing uses the identical graph and preserves an unrelated existing primary config.
		if _, err := invoke(args, "", options); err != nil {
			t.Fatal(err)
		}
		assertComposeWholeProjects(t, root)
		// Only the named output files may differ from the original tree.
		for path, contents := range before {
			if initTree(t, root)[path] != contents { // Source and pre-existing configuration remain caller-owned.
				t.Fatal("whole conversion changed an existing file", path)
			}
		}
	}
}

// assertComposeWholePreview checks that every independent service has a deterministic, distinct output.
func assertComposeWholePreview(t *testing.T, output string) {
	t.Helper()
	var preview struct {
		Apps   []string
		Files  map[string]string
		DryRun bool
	}
	// A whole-project receipt must expose all converted apps instead of inventing one selected app.
	if err := json.Unmarshal([]byte(output), &preview); err != nil {
		t.Fatal(err)
	}
	want := []string{"admin-ui", "cache", "data-store", "unrelated", "web-api"}
	// Shared dependencies count once and disconnected services still participate.
	if !preview.DryRun || !reflect.DeepEqual(preview.Apps, want) || len(preview.Files) != len(want) {
		t.Fatal("incomplete whole-project preview", preview)
	}
	paths := []string{}
	// Basenames are stable regardless of source YAML declaration order or temporary root location.
	for _, path := range sortedInitKeys(preview.Files) {
		paths = append(paths, filepath.Base(path))
	}
	if !reflect.DeepEqual(paths, []string{".hostlier.admin-ui", ".hostlier.cache", ".hostlier.data-store", ".hostlier.unrelated", ".hostlier.web-api"}) { // No arbitrary primary receives the unsuffixed path.
		t.Fatal(paths)
	}
}

// assertComposeIndependentApps verifies that conversion did not combine unrelated application lifecycles.
func assertComposeIndependentApps(t *testing.T, root string) {
	t.Helper()
	// Every declared service remains independent unless the user explicitly opts into sidecars.
	for _, name := range []string{"admin-ui", "cache", "data-store", "unrelated", "web-api"} {
		p := initReadProject(t, filepath.Join(root, ".hostlier."+name))
		if p.Name != name || len(p.Sidecars) != 0 { // Name normalization must agree with output paths.
			t.Fatal("service ownership changed", p.Name)
		}
	}
}

// assertComposeWholeProjects verifies publication, consumer edges and normalized storage across the complete graph.
func assertComposeWholeProjects(t *testing.T, root string) {
	t.Helper()
	assertComposeIndependentApps(t, root)
	web := initReadProject(t, filepath.Join(root, ".hostlier.web-api"))
	admin := initReadProject(t, filepath.Join(root, ".hostlier.admin-ui"))
	db := initReadProject(t, filepath.Join(root, ".hostlier.data-store"))
	cache := initReadProject(t, filepath.Join(root, ".hostlier.cache"))
	// More than one public app may exist; neither is demoted by arbitrary primary selection.
	if web.Endpoint.Exposure != "public" || admin.Endpoint.Exposure != "public" || db.Endpoint.Exposure != "private" || cache.Endpoint.Exposure != "private" {
		t.Fatal("Compose publication changed")
	}
	// Shared and transitive edges authorize actual consumers using normalized application names.
	if !reflect.DeepEqual(db.Endpoint.Consumers, []string{"admin-ui", "cache", "web-api"}) || !reflect.DeepEqual(cache.Endpoint.Consumers, []string{"web-api"}) {
		t.Fatal("Compose consumer relationships changed", db.Endpoint, cache.Endpoint)
	}
	// Storage ownership and stored secret references survive whole-project assembly.
	if db.Volumes["db-data"].Mount != "/var/lib/postgresql/data" || web.Secrets["TOKEN"] != "web-api-TOKEN" {
		t.Fatal("Compose data references changed")
	}
}

// TestComposeSelectedServiceDefaultsToSeparateDependencies makes placement optional when selecting one app graph.
func TestComposeSelectedServiceDefaultsToSeparateDependencies(t *testing.T) {
	root := initFixture(t, map[string]string{"compose.yaml": composeWholeProjectFixture})
	_, err := invoke([]string{"init", "--compose", "compose.yaml", "--service", "web_api"}, "", initOptions(t, root))
	// Headless selection includes the reachable graph without a redundant dependency decision.
	if err != nil {
		t.Fatal(err)
	}
	web := initReadProject(t, filepath.Join(root, ".hostlier"))
	db := initReadProject(t, filepath.Join(root, ".hostlier.data-store"))
	initReadProject(t, filepath.Join(root, ".hostlier.cache"))
	// Unselected apps cannot appear in the selected graph or acquire private consumer access.
	if web.Name != "web-api" || len(web.Sidecars) != 0 || !reflect.DeepEqual(db.Endpoint.Consumers, []string{"cache", "web-api"}) {
		t.Fatal("selected graph changed", web.Name, db.Endpoint)
	}
	// Service selection remains an actual filter rather than merely naming a preferred output file.
	for _, excluded := range []string{"admin-ui", "unrelated"} {
		if _, err := os.Stat(filepath.Join(root, ".hostlier."+excluded)); !os.IsNotExist(err) { // Only reachable dependencies belong in this conversion.
			t.Fatal("unselected service was converted", excluded, err)
		}
	}
}

// TestComposeWholeProjectRejectsBeforeWrites protects every output when one service or selection is invalid.
func TestComposeWholeProjectRejectsBeforeWrites(t *testing.T) {
	cases := map[string]string{
		"existing-output": composeWholeProjectFixture,
		"cycle":           "services: {a: {image: redis:7, depends_on: [b]}, b: {image: redis:7, depends_on: [a]}}\n",
		"invalid-service": "services: {a: {image: redis:7}, z: {image: example/private:1, expose: [8080]}}\n",
	}
	// Both preview and write mode validate the entire document before publishing any output.
	for name, document := range cases {
		root := initFixture(t, map[string]string{"compose.yaml": document})
		if name == "existing-output" { // A late-sorting conflict must also preserve all earlier output paths.
			if err := os.WriteFile(filepath.Join(root, ".hostlier.web-api"), []byte("existing deployment\n"), 0640); err != nil {
				t.Fatal(err)
			}
		}
		before := initTree(t, root)
		// A dry run may not advertise a conversion that its eventual write would refuse.
		for _, flags := range [][]string{{}, {"--dry-run"}} {
			args := append([]string{"init", "--compose", "compose.yaml"}, flags...)
			_, err := invoke(args, "", initOptions(t, root))
			if err == nil || !reflect.DeepEqual(before, initTree(t, root)) { // No partially converted topology can escape a failure.
				t.Fatal(name, "invalid conversion succeeded or wrote files", err)
			}
		}
	}
}

// TestComposeWholeProjectOverridesNeedATarget rejects ambiguity only when the caller requests a per-app change.
func TestComposeWholeProjectOverridesNeedATarget(t *testing.T) {
	flags := [][]string{{"--name", "renamed"}, {"--port", "9090"}, {"--route", "web.example.com"}, {"--dependencies", "sidecars"}, {"--dependencies", "cache=sidecar"}, {"--dependencies", "none"}}
	// Defaults need no selector, but overrides cannot choose an arbitrary owner or public endpoint.
	for _, override := range flags {
		root := initComposeFixture(t)
		before := initTree(t, root)
		_, err := invoke(append([]string{"init", "--compose", "compose.yaml"}, override...), "", initOptions(t, root))
		if err == nil || !strings.Contains(err.Error(), "--service") || !reflect.DeepEqual(before, initTree(t, root)) { // Ambiguous overrides cannot mutate any part of the project.
			t.Fatal(override, err)
		}
	}
}

// TestComposeSingleServiceKeepsPrimaryPath avoids a redundant selector for an unambiguous document.
func TestComposeSingleServiceKeepsPrimaryPath(t *testing.T) {
	root := initFixture(t, map[string]string{"compose.yaml": "services: {cache: {image: redis:7}}\n"})
	_, err := invoke([]string{"init", "--compose", "compose.yaml"}, "", initOptions(t, root))
	// Single-service conversion keeps the established ordinary deploy path.
	if err != nil {
		t.Fatal(err)
	}
	p := initReadProject(t, filepath.Join(root, ".hostlier"))
	if p.Name != "cache" || p.Endpoint.Exposure != "private" { // The convenience path cannot change exposure or identity.
		t.Fatal(p)
	}
}
