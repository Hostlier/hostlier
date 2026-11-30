package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
	"hostlier/internal/config"
	"hostlier/internal/model"
)

// TestWorkloadInitCreatesValidManifests exercises real CLI parsing and deployment validation.
func TestWorkloadInitCreatesValidManifests(t *testing.T) {
	cases := []struct {
		name, output string
		args         []string
	}{
		{"service", ".hostlier", []string{"--kind", "service", "--image", "example/api:1", "--port", "3000", "--route", "api.example.com"}},
		{"container", ".hostlier", []string{"--kind", "service", "--context", "build", "--architecture", "arm64"}},
		{"cron", ".hostlier", []string{"--kind", "cron", "--image", "example/reports:1", "--schedule", "0 7 * * 1-5", "--time-zone", "Europe/London", "--command", `["/app/report"]`, "--args", `["--title","two words; $(touch SHOULD_NOT_EXIST)",""]`}},
		{"cron-container", ".hostlier", []string{"--kind", "cron", "--context", ".", "--schedule", "@daily", "--command", `["/app/report"]`}},
		{"memory", ".hostlier", []string{"--kind", "memory", "--export", "workspace", "--path", "/srv/shared/projects", "--protocols", "webdav,s3", "--read-only"}},
		{"sidecar", ".hostlier.chosen", []string{"--kind", "sidecar", "--image", "redis:7.4", "--port", "6379", "--health-exec", `["redis-cli","ping"]`}},
	}
	// Each fixture has no runtime or installed package dependency.
	for _, tc := range cases {
		// Both previews and writes must produce a valid authored project.
		t.Run(tc.name, func(t *testing.T) {
			root := initFixture(t, nil)
			args := append([]string{"init", "--name", "chosen"}, tc.args...)
			output, err := invoke(append(args, "--dry-run", "--json"), "", initOptions(t, root))
			// A preview must neither create a manifest nor run the literal command.
			if err != nil || len(initTree(t, root)) != 0 {
				t.Fatalf("preview: %v, %s", err, output)
			}
			var preview struct{ Files map[string]string }
			// Confirm the preview is the exact file that will be saved.
			if err := json.Unmarshal([]byte(output), &preview); err != nil {
				t.Fatal(err)
			}
			_, err = invoke(args, "", initOptions(t, root))
			// Scaffolding performs only the authorized local write.
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, tc.output)
			project := initReadProject(t, path)
			assertWorkloadInitProject(t, tc.name, project)
			previewPath, err := filepath.EvalSymlinks(path)
			// The CLI canonicalizes system temporary-directory symlinks.
			if err != nil {
				t.Fatal(err)
			}
			// A new manifest is the only output and agrees with the preview.
			if got := initTree(t, root); len(got) != 1 || got[path] != preview.Files[previewPath] {
				t.Fatal("write differed from preview")
			}
		})
	}
}

// assertWorkloadInitProject checks meaningful source, scheduling and export behavior.
func assertWorkloadInitProject(t *testing.T, kind string, p model.Project) {
	t.Helper()
	// All scaffold kinds honor the chosen identity.
	if p.Name != "chosen" {
		t.Fatal(p.Name)
	}
	// Different manifests must preserve their own runtime contracts.
	switch kind {
	// Services use v2's source and endpoint fields.
	case "service":
		assertWorkloadInitService(t, p)
	// Local contexts are portable and retain explicit target architecture.
	case "container":
		// Local contexts are portable and retain explicit target architecture.
		if p.Source.Container.Context != "build" || p.Source.Container.Architecture != "arm64" {
			t.Fatal(p.Source)
		}
	// Standalone jobs retain their scheduling and argument contracts.
	case "cron", "cron-container":
		assertWorkloadInitCron(t, kind, p)
	// Host paths are declarations and do not need to exist on this laptop.
	case "memory":
		assertWorkloadInitMemory(t, p)
	// Attach consumes an ordinary v2 member manifest with local exposure.
	case "sidecar":
		assertWorkloadInitServiceSidecar(t, p)
	}
}

// assertWorkloadInitService verifies the explicit endpoint and immutable source selection.
func assertWorkloadInitService(t *testing.T, p model.Project) {
	t.Helper()
	// Services use v2's source and endpoint fields.
	if p.Version != 2 || p.Source.Image != "example/api:1" || p.Endpoint.Port != 3000 || p.Endpoint.Route != "api.example.com" {
		t.Fatal(p)
	}
}

// assertWorkloadInitMemory verifies the export's host path, protocols and read policy.
func assertWorkloadInitMemory(t *testing.T, p model.Project) {
	t.Helper()
	want := model.MemoryExport{Path: "/srv/shared/projects", Protocols: []string{"webdav", "s3"}, ReadOnly: true}
	// Memory uses its own version without inheriting service fields.
	if p.Version != 3 || p.Kind != "memory" || !reflect.DeepEqual(p.Exports["workspace"], want) {
		t.Fatal(p)
	}
}

// assertWorkloadInitCron verifies argv literals and the UTC default without running commands.
func assertWorkloadInitCron(t *testing.T, kind string, p model.Project) {
	t.Helper()
	// Cron has no listener or service lifecycle settings.
	if p.Kind != "cron" || p.Endpoint != nil || p.Workload != "" || !reflect.DeepEqual(p.Command, []string{"/app/report"}) {
		t.Fatal(p)
	}
	// Explicit time zones and argument bytes must survive serialization.
	if kind == "cron" {
		want := model.CronSchedule{Schedule: "0 7 * * 1-5", TimeZone: "Europe/London", Command: []string{"/app/report"}, Args: []string{"--title", "two words; $(touch SHOULD_NOT_EXIST)", ""}}
		got := model.CronSchedule{Schedule: p.Schedule, TimeZone: p.TimeZone, Command: p.Command, Args: p.Args}
		// Compare the entire process contract, including the literal shell metacharacters.
		if !reflect.DeepEqual(got, want) {
			t.Fatal(p)
		}
	} else if p.TimeZone != "Etc/UTC" || p.Source.Container.Architecture != "amd64" { // Omitted schedules use UTC, and local builds target amd64.
		t.Fatal(p)
	}
}

const workloadInitExisting = `# Keep the project comment.
version: 2
name: existing
source: {image: 'example/app:1'} # Keep source style.
endpoint: {exposure: public, port: 8080, route: app.example.com}
env: {MESSAGE: 'two words'}
secrets:
  TOKEN: 'private-marker'
  STORED: secret://existing-token
  LOCAL: $LOCAL_TOKEN
packages:
  custom: {setting: keep}
volumes:
  data: {mount: /data, size: 1Gi}
configs:
  greeting:
    mount: /etc/greeting
    content: |
      Keep this content.
cron:
  old: # Keep the old job.
    schedule: '@daily'
    command: [/app/old]
sidecars:
  old-worker:
    source: {image: 'example/worker:1'}
    workload: worker
    endpoint: {exposure: none}
    health: {exec: [test, -f, /tmp/ready]}
`

// TestWorkloadInitAddPreservesAuthoredConfig checks both namespaces and existing entries.
func TestWorkloadInitAddPreservesAuthoredConfig(t *testing.T) {
	cases := []struct {
		name, section string
		args          []string
	}{
		{"cron", "cron", []string{"--add", "cron", "--schedule", "@hourly", "--command", `["/app/report"]`}},
		{"service", "sidecars", []string{"--add", "sidecar", "--image", "example/cache:1", "--port", "6379", "--health-exec", `["redis-cli","ping"]`}},
		{"worker", "sidecars", []string{"--add", "sidecar", "--context", "worker", "--workload", "worker", "--command", `["/app/worker"]`, "--health-exec", `["test","-f","/tmp/ready"]`}},
	}
	// Each addition must retain all unrelated typed and authoring-only fields.
	for _, tc := range cases {
		// Run preview, commit and duplicate rejection against the same snapshot.
		t.Run(tc.name, func(t *testing.T) {
			root := initFixture(t, map[string]string{".hostlier": workloadInitExisting, ".env": "UNRELATED=untouched\n"})
			path := filepath.Join(root, ".hostlier")
			// Atomic replacement must preserve the authored access mode.
			if err := os.Chmod(path, 0640); err != nil {
				t.Fatal(err)
			}
			args := append([]string{"init", "--name", "new-entry"}, tc.args...)
			before := initTree(t, root)
			preview, err := invoke(append(args, "--dry-run", "--json"), "", initOptions(t, root))
			// Existing private sources are never echoed or evaluated by a preview.
			if err != nil || strings.Contains(preview, "private-marker") || !reflect.DeepEqual(before, initTree(t, root)) {
				t.Fatal("unsafe preview", err, preview)
			}
			// The addition must be concrete in the preview.
			if !strings.Contains(preview, "new-entry") {
				t.Fatal(preview)
			}
			_, err = invoke(args, "", initOptions(t, root))
			// The complete candidate must pass deployment input validation.
			if err != nil {
				t.Fatal(err)
			}
			project := initReadProject(t, path)
			assertWorkloadInitAddition(t, tc.name, project)
			assertWorkloadInitPreserved(t, root, tc.section)
			assertWorkloadInitFailsUnchanged(t, root, args, "Refusing to overwrite")
		})
	}
}

// assertWorkloadInitAddition checks the new entry as well as preservation of its siblings.
func assertWorkloadInitAddition(t *testing.T, kind string, p model.Project) {
	t.Helper()
	// Attached schedules have a command and explicit UTC default.
	if kind == "cron" {
		want := model.CronSchedule{Schedule: "@hourly", TimeZone: "Etc/UTC", Command: []string{"/app/report"}}
		if !reflect.DeepEqual(p.Cron["new-entry"], want) { // Every job field must survive the merge.
			t.Fatal(p.Cron)
		}
		return
	}
	member := p.Sidecars["new-entry"]
	// Worker members have their own source and no listener.
	if kind == "worker" {
		if member.Workload != "worker" || member.Endpoint.Exposure != "none" || member.Source.Container.Context != "worker" { // Worker defaults cannot leak service settings.
			t.Fatal(member)
		}
		return
	}
	assertWorkloadInitServiceSidecar(t, member)
}

// assertWorkloadInitServiceSidecar checks service members in both file and embedded forms.
func assertWorkloadInitServiceSidecar(t *testing.T, member model.Project) {
	t.Helper()
	want := &model.Endpoint{Exposure: "loopback", Port: 6379}
	// The port and probe must describe the same explicit service selection.
	if !reflect.DeepEqual(member.Endpoint, want) || !reflect.DeepEqual(member.Health.Exec, []string{"redis-cli", "ping"}) {
		t.Fatal(member)
	}
}

// TestWorkloadInitPreservesUnpreparedConfigs checks files used as deployment-time config sources.
func TestWorkloadInitPreservesUnpreparedConfigs(t *testing.T) {
	manifest := strings.Replace(workloadInitExisting, "content: |\n      Keep this content.", "file: configs/greeting.txt", 1)
	root := initFixture(t, map[string]string{".hostlier": manifest})
	args := []string{"init", "--add", "cron", "--name", "new-job", "--schedule", "@daily", "--command", `["run"]`}
	// Source files may be supplied later when the project is deployed.
	if _, err := invoke(args, "", initOptions(t, root)); err != nil {
		t.Fatal(err)
	}
	got := initTree(t, root)[filepath.Join(root, ".hostlier")]
	// Validation placeholders must never replace the authored file source.
	if !strings.Contains(got, "file: configs/greeting.txt") || !strings.Contains(got, "new-job:") {
		t.Fatal("expected the managed config path and the new job")
	}
}

// assertWorkloadInitPreserved compares the entire YAML document after removing only the new entry.
func assertWorkloadInitPreserved(t *testing.T, root, section string) {
	t.Helper()
	path := filepath.Join(root, ".hostlier")
	after := initTree(t, root)
	var original, updated map[string]any
	// Syntax-aware editing must preserve every preexisting value.
	if yaml.Unmarshal([]byte(workloadInitExisting), &original) != nil || yaml.Unmarshal([]byte(after[path]), &updated) != nil {
		t.Fatal("invalid YAML")
	}
	delete(updated[section].(map[string]any), "new-entry")
	// Compare package inputs, secrets, literal blocks and both workload namespaces together.
	if !reflect.DeepEqual(original, updated) || after[filepath.Join(root, ".env")] != "UNRELATED=untouched\n" {
		t.Fatal("unrelated configuration changed")
	}
	// Comments and the quoted image style are part of the authored document.
	for _, marker := range []string{"# Keep the project comment.", "# Keep source style.", "# Keep the old job.", "'example/app:1'", "content: |"} {
		if !strings.Contains(after[path], marker) { // A typed round trip would discard these authoring details.
			t.Fatalf("lost %q", marker)
		}
	}
	info, err := os.Stat(path)
	// Permissions must survive atomic publication.
	if err != nil || info.Mode().Perm() != 0640 {
		t.Fatal(info, err)
	}
}

// assertWorkloadInitFailsUnchanged treats any rejection as a no-write transaction.
func assertWorkloadInitFailsUnchanged(t *testing.T, root string, args []string, message string) {
	t.Helper()
	before := initTree(t, root)
	_, err := invoke(args, "", initOptions(t, root))
	// Neither malformed inputs nor conflicts may overwrite existing files.
	if err == nil || !strings.Contains(err.Error(), message) || !reflect.DeepEqual(before, initTree(t, root)) {
		t.Fatalf("args=%v: error=%v; expected %q and unchanged tree", args, err, message)
	}
}

// TestWorkloadInitRejectsInvalidOptions covers flag isolation and semantic validation before writes.
func TestWorkloadInitRejectsInvalidOptions(t *testing.T) {
	cases := [][]string{
		{"--kind", "unknown"},
		{"--kind", ""},
		{"--kind", "service", "--add", "cron"},
		{"--kind", "service", "--detect"},
		{"--kind", "service", "--package", "minion"},
		{"--kind", "service", "--image", "example/app:1", "--context", "."},
		{"--kind", "service", "--image", "https://bad"},
		{"--kind", "service", "--image", "example/app:1", "--port", "0"},
		{"--kind", "service", "--context", ".", "--architecture", "invalid"},
		{"--kind", "service"},
		{"--kind", "cron", "--image", "example/app:1", "--schedule", "invalid", "--command", `["run"]`},
		{"--kind", "cron", "--image", "example/app:1", "--schedule", "@daily", "--time-zone", "Local", "--command", `["run"]`},
		{"--kind", "cron", "--image", "example/app:1", "--schedule", "@daily"},
		{"--kind", "memory", "--export", "files", "--path", "relative"},
		{"--kind", "memory", "--export", "files", "--path", "/"},
		{"--kind", "memory", "--export", "files", "--path", "/srv/files", "--protocols", "ftp"},
		{"--kind", "memory", "--export", "files", "--path", "/srv/files", "--protocols", "s3,s3"},
		{"--add", "cron", "--schedule", "@daily", "--command", `["run"]`},
		{"--add", "sidecar", "--name", "cache", "--image", "example/cache:1", "--port", "6379"},
		{"--add", "sidecar", "--name", "cache", "--image", "example/cache:1", "--port", "8080", "--health-exec", `["redis-cli","ping"]`},
		{"--add", "sidecar", "--name", "app", "--image", "example/cache:1", "--port", "6379", "--health-exec", `["redis-cli","ping"]`},
		{"--add", "cron", "--name", "daily", "--image", "example/other:1", "--schedule", "@daily", "--command", `["run"]`},
		{"--add", "cron", "--name", "daily-", "--schedule", "@daily", "--command", `["run"]`},
	}
	// Invalid inputs must also leave authored environment and build files alone.
	for _, args := range cases {
		files := map[string]string{}
		// New-workload errors must occur even when there is no existing-file conflict.
		if args[0] == "--add" {
			files[".hostlier"] = workloadInitExisting
		}
		root := initFixture(t, files)
		assertWorkloadInitFailsUnchanged(t, root, append([]string{"init"}, args...), "")
	}
}

// TestWorkloadInitArgvRejectsShellStringsAndNulls prevents lossy or ambiguous command conversion.
func TestWorkloadInitArgvRejectsShellStringsAndNulls(t *testing.T) {
	// Strings must be explicitly represented as literal argv elements.
	for _, value := range []string{`echo hello`, `"echo hello"`, `null`, `[]`, `[null]`, `["run",null]`, `[1]`, `[""]`} {
		root := initFixture(t, nil)
		args := []string{"init", "--kind", "cron", "--image", "example/app:1", "--schedule", "@daily", "--command", value}
		assertWorkloadInitFailsUnchanged(t, root, args, "JSON array")
	}
}

// TestWorkloadInitAddRejectsIncompatibleManifests preserves invalid, foreign and incomplete configs.
func TestWorkloadInitAddRejectsIncompatibleManifests(t *testing.T) {
	cases := []string{
		"version: 2\npackages: {}\n",
		"version: 2\nname: bad\nname: duplicate\n",
		"version: 2\nsource: [invalid\n",
		workloadInitExisting + "---\nname: another\n",
		workloadInitExisting + "unknown: private-marker\n",
		strings.Replace(workloadInitExisting, "env: {", "env: &vars {", 1) + "bindings: *vars\n",
		"version: 2\nkind: cron\nname: report\nsource: {image: 'example/app:1'}\nschedule: '@daily'\ncommand: [run]\n",
		"version: 3\nkind: memory\nname: library\nexports: {data: {path: /srv/data, protocols: [webdav]}}\n",
	}
	// Parsing and whole-project validation must precede mutation.
	for _, manifest := range cases {
		root := initFixture(t, map[string]string{".hostlier": manifest})
		args := []string{"init", "--add", "cron", "--name", "new-job", "--schedule", "@daily", "--command", `["run"]`}
		assertWorkloadInitFailsUnchanged(t, root, args, "")
	}
}

// TestWorkloadInitExistingAndMissingFiles checks exclusive creation and required attachment targets.
func TestWorkloadInitExistingAndMissingFiles(t *testing.T) {
	root := initFixture(t, map[string]string{".hostlier": workloadInitExisting})
	assertWorkloadInitFailsUnchanged(t, root, []string{"init", "--kind", "service", "--image", "example/new:1"}, "Refusing to overwrite")
	assertWorkloadInitFailsUnchanged(t, root, []string{"init", "--kind", "service", "--image", "example/new:1", "--dry-run"}, "Refusing to overwrite")
	missing := initFixture(t, nil)
	assertWorkloadInitFailsUnchanged(t, missing, []string{"init", "--add", "cron", "--name", "daily", "--schedule", "@daily", "--command", `["run"]`}, "existing .hostlier")
}

// TestWorkloadInitCreatesSidecarBesideApp checks that member scaffolds never replace the parent.
func TestWorkloadInitCreatesSidecarBesideApp(t *testing.T) {
	root := initFixture(t, map[string]string{".hostlier": workloadInitExisting})
	args := []string{"init", "--kind", "sidecar", "--image", "redis:7.4", "--port", "6379", "--health-exec", `["redis-cli","ping"]`}
	// Member templates can be created inside an existing application directory.
	if _, err := invoke(args, "", initOptions(t, root)); err != nil {
		t.Fatal(err)
	}
	files := initTree(t, root)
	// Only the member template is added to the project directory.
	if files[filepath.Join(root, ".hostlier")] != workloadInitExisting || files[filepath.Join(root, ".hostlier.sidecar")] == "" {
		t.Fatal("expected the unchanged application manifest and a new member file")
	}
	assertWorkloadInitFailsUnchanged(t, root, args, "Refusing to overwrite")
}

// TestWorkloadInitLegacyCronAndDirectory supports v1 attached jobs without migrating the service.
func TestWorkloadInitLegacyCronAndDirectory(t *testing.T) {
	root := initFixture(t, map[string]string{"nested/.hostlier": "version: 1\nname: legacy\nimage: example/app:1\nport: 8080\n"})
	args := []string{"app", "init", "--directory", "nested", "--add", "cron", "--name", "daily", "--schedule", "@daily", "--command", `["run"]`}
	_, err := invoke(args, "", initOptions(t, root))
	// Group aliases and relative directory selection must reach the same initializer.
	if err != nil {
		t.Fatal(err)
	}
	p := initReadProject(t, filepath.Join(root, "nested", ".hostlier"))
	// Legacy declarations remain legacy, and the job receives the UTC default.
	if p.Version != 1 || p.Image != "example/app:1" || p.Cron["daily"].TimeZone != "Etc/UTC" {
		t.Fatal(p)
	}
}

// TestWorkloadInitRejectsSymlinkManifest protects external targets even during preview.
func TestWorkloadInitRejectsSymlinkManifest(t *testing.T) {
	root := initFixture(t, nil)
	outside := initFixture(t, map[string]string{".hostlier": workloadInitExisting})
	// The selected project must not follow a linked manifest.
	if err := os.Symlink(filepath.Join(outside, ".hostlier"), filepath.Join(root, ".hostlier")); err != nil {
		t.Fatal(err)
	}
	before := initTree(t, outside)
	args := []string{"init", "--add", "cron", "--name", "daily", "--schedule", "@daily", "--command", `["run"]`, "--dry-run"}
	assertWorkloadInitFailsUnchanged(t, root, args, "regular file")
	// The external target retains every byte after rejection.
	if !reflect.DeepEqual(before, initTree(t, outside)) {
		t.Fatal("symlink target changed")
	}
}

// TestDecodeProjectSnapshotMatchesFile ensures additions validate the same secret model as deploy.
func TestDecodeProjectSnapshotMatchesFile(t *testing.T) {
	root := initFixture(t, map[string]string{".hostlier": workloadInitExisting})
	want, err := config.ReadProjectSources(filepath.Join(root, ".hostlier"), "")
	// A file input must be valid before comparing the in-memory decoder.
	if err != nil {
		t.Fatal(err)
	}
	got, err := config.DecodeProjectSources([]byte(workloadInitExisting), "")
	// Secret values remain private inputs while reference identities stay stable.
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal("snapshot decoding differs", err)
	}
}
