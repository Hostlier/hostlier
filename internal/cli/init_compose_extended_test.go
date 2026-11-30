package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"hostlier/internal/config"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const composeExtendedBase = `name: example
services:
  app:
    image: redis:7
    command: [redis-server, --save, '']
    env_file: [base.env]
    environment: [NODE_ENV=development, TOKEN=private-base]
    volumes: ['./data:/data']
    depends_on: [db]
    networks:
      backend: {aliases: [primary]}
  db:
    image: postgres:17
    networks: [backend]
  debug:
    image: redis:7
    profiles: [debug]
    networks: [backend]
networks:
  backend: {internal: true}
`

const composeExtendedOverride = `services:
  app:
    command: [redis-server, --appendonly, 'yes']
    env_file:
      - {path: absent.env, required: false}
      - {path: raw.env, format: raw}
    environment: {NODE_ENV: production, TOKEN: private-override}
    volumes:
      - {type: bind, source: ./replacement, target: /data, read_only: true, bind: {create_host_path: false}}
    depends_on: {db: {condition: service_started}}
    networks:
      backend: {aliases: [cache]}
`

// extendedComposeFixture keeps private input values observable without permitting them in generated files.
func extendedComposeFixture(t *testing.T) string {
	t.Helper()
	return initFixture(t, map[string]string{"compose.yaml": composeExtendedBase, "production.yaml": composeExtendedOverride, "base.env": "NODE_ENV=development\nFILE_TOKEN='private-file-value'\nMULTILINE='first\nsecond'\n", "raw.env": "RAW_TOKEN=\"$PRIVATE_LITERAL\"\n"})
}

// TestComposeExtendedConversion covers the actual CLI, merged topology and safe server path translation together.
func TestComposeExtendedConversion(t *testing.T) {
	root := extendedComposeFixture(t)
	before := initTree(t, root)
	args := []string{"init", "--compose", "compose.yaml", "--compose", "production.yaml", "--bind-root", "/srv/example"}
	out, err := invoke(append(args, "--dry-run", "--json"), "", initOptions(t, root))
	if err != nil || !reflect.DeepEqual(before, initTree(t, root)) { // Preview must not read bind contents or create outputs.
		t.Fatal("preview failed or changed inputs", err)
	}
	for _, private := range []string{"private-base", "private-override", "private-file-value", "$PRIVATE_LITERAL"} { // Credential values stay out of receipts as well as generated manifests.
		if strings.Contains(out, private) {
			t.Fatal("credential escaped conversion")
		}
	}
	if _, err := invoke(args, "", initOptions(t, root)); err != nil { // A successful preview and write use the same merged model.
		t.Fatal(err)
	}
	p := initReadProject(t, filepath.Join(root, ".hostlier.app"))
	if p.Env["NODE_ENV"] != "production" || !reflect.DeepEqual(p.Args, []string{"redis-server", "--appendonly", "yes"}) { // Mapping overrides replace sequence values and commands replace rather than append.
		t.Fatal("override precedence changed")
	}
	if len(p.Binds) != 1 || len(p.Volumes) != 0 { // Mount-target uniqueness replaces the earlier bind.
		t.Fatal("mount override was appended")
	}
	for _, bind := range p.Binds { // Relative server paths must not contain the developer's local project path.
		if bind.Source != "/srv/example/replacement" || bind.Mount != "/data" || !bind.ReadOnly {
			t.Fatal(bind)
		}
	}
	for _, name := range []string{"TOKEN", "FILE_TOKEN", "MULTILINE", "RAW_TOKEN"} { // dotenv and raw file destinations use the ordinary explicit secret setup contract.
		if p.Secrets[name] != "app-"+name {
			t.Fatal("missing environment destination", name)
		}
	}
	network := p.Networks["example-backend"]
	if !network.Internal || !reflect.DeepEqual(network.Aliases, []string{"app", "primary", "cache"}) || network.Peers["db"] != "db" || network.Peers["debug"] != "" { // Disabled profiles must not grant network access or appear in discovery.
		t.Fatal(network)
	}
}

// TestComposeProfiles selects active services before opening their environment files or constructing mounts.
func TestComposeProfiles(t *testing.T) {
	root := initFixture(t, map[string]string{"compose.yaml": "services:\n  base: {image: redis:7}\n  debug: {image: redis:7, profiles: [debug]}\n  tools: {image: redis:7, profiles: [tools]}\n  disabled: {image: redis:7, profiles: [broken], env_file: missing.env}\n"})
	cases := []struct {
		profiles []string
		service  string
		want     []string
	}{
		{nil, "", []string{"base"}},
		{[]string{"debug"}, "", []string{"base", "debug"}},
		{[]string{"debug", "tools"}, "", []string{"base", "debug", "tools"}},
		{[]string{"debug,tools"}, "", []string{"base", "debug", "tools"}},
		{nil, "debug", []string{"base", "debug"}},
	}
	for _, test := range cases { // Activation is deterministic and never consults COMPOSE_PROFILES.
		apps, err := detectComposeProject(root, composeInitOptions{Files: []string{"compose.yaml"}, Profiles: test.profiles, Service: test.service, Architecture: "amd64"})
		if err != nil || !reflect.DeepEqual(sortedInitKeys(apps), test.want) {
			t.Fatal("profile selection changed", test, err)
		}
	}
	if _, err := detectComposeProject(root, composeInitOptions{Files: []string{"compose.yaml"}, Profiles: []string{"*"}}); err == nil { // Wildcard includes the missing required env_file and therefore must fail.
		t.Fatal("wildcard silently skipped a profiled service")
	}
}

// TestComposeOverrideResetAndReplace checks whole-field replacement and nested environment removal across syntax forms.
func TestComposeOverrideResetAndReplace(t *testing.T) {
	root := initFixture(t, map[string]string{
		"compose.yaml":  "services: {cache: {image: redis:7, environment: ['NODE_ENV=development', 'TOKEN=private'], volumes: ['/srv/old:/data'], command: [old]}}\n",
		"override.yaml": "services:\n  cache:\n    environment: {TOKEN: !reset null, NODE_ENV: production}\n    volumes: !override ['/srv/new:/data:ro']\n    command: !reset null\n",
	})
	apps, err := detectComposeProject(root, composeInitOptions{Files: []string{"compose.yaml", "override.yaml"}, Architecture: "amd64"})
	if err != nil { // Resetting a list-form environment key must remove its inherited secret destination.
		t.Fatal(err)
	}
	p := apps["cache"].Project
	if p.Secrets["TOKEN"] != "" || p.Env["NODE_ENV"] != "production" || len(p.Args) != 0 || len(p.Binds) != 1 {
		t.Fatal("reset or replacement semantics changed")
	}
	if err := config.ValidateInput(p); err != nil { // Merged fields must also satisfy deployment validation.
		t.Fatal(err)
	}
}

// TestComposeAutomaticOverrideAndRelativeFiles preserves first-file path resolution and explicit ordering.
func TestComposeAutomaticOverrideAndRelativeFiles(t *testing.T) {
	root := initFixture(t, map[string]string{"compose.yaml": "services: {cache: {image: redis:7, command: [base]}}\n", "compose.override.yaml": "services: {cache: {command: [automatic]}}\n"})
	out, err := invoke([]string{"init", "--detect", "--dry-run", "--json"}, "", initOptions(t, root))
	if err != nil || !strings.Contains(out, "automatic") { // Discovery includes one conventional override without asking for redundant flags.
		t.Fatal(err)
	}
	out, err = invoke([]string{"init", "--compose", "compose.yaml", "--dry-run", "--json"}, "", initOptions(t, root))
	if err != nil || strings.Contains(out, "automatic") { // An explicit file list uses exactly that list.
		t.Fatal("explicit file acquired an implicit override", err)
	}
	root = initFixture(t, map[string]string{"project/base.yaml": "name: nested\nservices: {cache: {image: redis:7}}", "overrides/prod.yaml": "services: {cache: {env_file: service.env}}", "project/service.env": "TOKEN=private\n"})
	apps, err := detectComposeProject(root, composeInitOptions{Files: []string{"project/base.yaml", "overrides/prod.yaml"}, Architecture: "amd64"})
	if err != nil || apps["cache"].Project.Secrets["TOKEN"] != "cache-TOKEN" { // Relative resources introduced in overrides resolve beside the first Compose file.
		t.Fatal("wrong override path base", err)
	}
}

// TestComposeExtendedRejections rejects meaningful unsupported behavior before writing any files.
func TestComposeExtendedRejections(t *testing.T) {
	cases := map[string]string{
		"escaping-bind":       "services: {cache: {image: redis:7, volumes: ['../escape:/data']}}",
		"empty-bind":          "services: {cache: {image: redis:7, volumes: [{type: bind, source: '', target: /data}]}}",
		"overlapping-bind":    "services: {cache: {image: redis:7, volumes: ['/srv/one:/data', '/srv/two:/data/nested']}}",
		"external-network":    "services: {cache: {image: redis:7, networks: [external]}}\nnetworks: {external: {external: true}}",
		"scalar-network":      "services: {cache: {image: redis:7, networks: invalid}}",
		"conflicting-alias":   "services: {one: {image: redis:7, networks: {default: {aliases: [shared]}}}, two: {image: redis:7, networks: {default: {aliases: [shared]}}}}",
		"disabled-dependency": "services: {cache: {image: redis:7, depends_on: [db]}, db: {image: postgres:17, profiles: [db]}}",
		"escape-env-file":     "services: {cache: {image: redis:7, env_file: [{path: ../missing.env, required: false}]}}",
		"sequence-reset":      "services: {cache: {image: redis:7, command: [!reset private-value]}}",
	}
	for name, document := range cases { // No rejection may leave an apparently deployable partial project.
		t.Run(name, func(t *testing.T) {
			root := composeFixture(t, document)
			before := initTree(t, root)
			_, err := invoke([]string{"init", "--compose", "compose.yaml", "--bind-root", "/srv/example"}, "", initOptions(t, root))
			if err == nil || !reflect.DeepEqual(before, initTree(t, root)) {
				t.Fatal("invalid conversion changed the project", err)
			}
		})
	}
}

// TestComposeExtendedParserParity compares actual multi-file, profile, environment and network behavior to Docker Compose.
func TestComposeExtendedParserParity(t *testing.T) {
	if os.Getenv("HOSTLIER_COMPOSE_CONFORMANCE") != "1" { // Unit tests do not require a Docker installation or daemon.
		t.Skip("set HOSTLIER_COMPOSE_CONFORMANCE=1 to compare with docker compose config")
	}
	root := extendedComposeFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "compose", "--project-directory", root, "--profile", "debug", "-f", filepath.Join(root, "compose.yaml"), "-f", filepath.Join(root, "production.yaml"), "config", "--format", "json")
	output, err := cmd.CombinedOutput()
	if err != nil { // Compose config validates inputs without starting containers or contacting a daemon.
		t.Fatalf("docker compose config failed: %v", err)
	}
	var oracle struct {
		Services map[string]struct {
			Command     []string
			Environment map[string]string
			Networks    map[string]struct{ Aliases []string }
			Volumes     []struct {
				Source, Target string
				ReadOnly       bool `json:"read_only"`
			}
		}
		Networks map[string]struct{ Internal bool }
	}
	if err := json.Unmarshal(bytes.ReplaceAll(output, []byte("$$"), []byte("$")), &oracle); err != nil { // Canonical JSON supplies an independent field-level oracle.
		t.Fatal(err)
	}
	apps, err := detectComposeProject(root, composeInitOptions{Files: []string{"compose.yaml", "production.yaml"}, Profiles: []string{"debug"}, BindRoot: root, Architecture: "amd64"})
	if err != nil || !reflect.DeepEqual(sortedInitKeys(apps), sortedInitKeys(oracle.Services)) { // Active services must match Compose profile filtering.
		t.Fatal("profile parity failed", err)
	}
	p, want := apps["app"].Project, oracle.Services["app"]
	if !reflect.DeepEqual(p.Args, want.Command) || p.Env["NODE_ENV"] != want.Environment["NODE_ENV"] { // Override command and inline-environment precedence must agree.
		t.Fatal("command or environment parity failed")
	}
	for key := range want.Environment { // Private values intentionally become references, but no destination may be lost.
		if _, literal := p.Env[key]; !literal && p.Secrets[key] == "" {
			t.Fatal("environment destination parity failed")
		}
	}
	for _, bind := range p.Binds { // Bind resolution uses the same base when explicitly given an equivalent server root.
		if bind.Source != want.Volumes[0].Source || bind.Mount != want.Volumes[0].Target || bind.ReadOnly != want.Volumes[0].ReadOnly {
			t.Fatal("bind override parity failed")
		}
	}
	network := p.Networks["example-backend"]
	if network.Internal != oracle.Networks["backend"].Internal || !reflect.DeepEqual(network.Aliases[1:], want.Networks["backend"].Aliases) { // Service-name discovery is implicit in Compose; extra aliases are explicit.
		t.Fatal("network parity failed")
	}
}
