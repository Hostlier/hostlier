package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hostlier/internal/model"
)

type varTestCall struct {
	method, path string
	body         any
}

type varTestClient struct {
	calls []varTestCall
	reply func(varTestCall) (any, error)
}

func (c *varTestClient) Request(_ context.Context, method, path string, body, result any) error {
	req := varTestCall{method: method, path: path, body: body}
	c.calls = append(c.calls, req)
	var value any = map[string]any{}
	if c.reply != nil {
		var err error
		value, err = c.reply(req)
		if err != nil {
			return err
		}
	}
	if result != nil {
		raw, _ := json.Marshal(value)
		return json.Unmarshal(raw, result)
	}
	return nil
}

func runVarCLI(args []string, options Options) (string, error) {
	var out bytes.Buffer
	err := RunWithOptions(context.Background(), args, strings.NewReader(""), &out, io.Discard, options)
	return out.String(), err
}

// TestCLIVariablePrecedence verifies --var > --var-file (in order) > HOSTLIER_VAR_* > defaults.
func TestCLIVariablePrecedence(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	digest := "hostlier.local/artifacts@sha256:" + strings.Repeat("b", 64)
	manifest := `
version: 2
name: ${{ var.APP }}
vars:
  APP: from-default
  FROM_ENV: from-default
  FROM_FILE1: from-default
  FROM_FILE2: from-default
  FROM_FLAG: from-default
  PORT: 8080
source:
  image: ` + digest + `
endpoint:
  exposure: public
  port: ${{ var.PORT }}
  route: https://${{ var.APP }}.example.com
env:
  V_ENV: ${{ var.FROM_ENV }}
  V_FILE1: ${{ var.FROM_FILE1 }}
  V_FILE2: ${{ var.FROM_FILE2 }}
  V_FLAG: ${{ var.FROM_FLAG }}
`
	if err := os.WriteFile(filepath.Join(dir, ".hostlier"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "base.yaml"), []byte("FROM_FILE1: file1\nFROM_FILE2: file1\nFROM_FLAG: file1\nPORT: 9000\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env.override"), []byte("FROM_FILE2=file2\nFROM_FLAG=file2\n"), 0600); err != nil {
		t.Fatal(err)
	}

	var planned model.Project
	f := &varTestClient{
		reply: func(c varTestCall) (any, error) {
			if c.path == "/v1/plans" {
				raw, _ := json.Marshal(c.body.(map[string]any)["spec"])
				_ = json.Unmarshal(raw, &planned)
				return map[string]any{"id": "plan", "fingerprint": "fp", "spec": c.body}, nil
			}
			return map[string]any{}, nil
		},
	}
	_, err := runVarCLI(
		[]string{"plan", "--var-file", "base.yaml", "--var-file", ".env.override", "--var", "FROM_FLAG=cli-flag", "--var", "PORT=7070"},
		Options{
			Client: f,
			Home:   home,
			CWD:    dir,
			Environment: map[string]string{
				"HOSTLIER_VAR_FROM_ENV":   "env-val",
				"HOSTLIER_VAR_FROM_FILE1": "env-loses-to-file",
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if planned.Name != "from-default" || planned.Port != 7070 {
		t.Fatalf("unexpected identity/port: name=%q port=%d", planned.Name, planned.Port)
	}
	if planned.Env["V_ENV"] != "env-val" || planned.Env["V_FILE1"] != "file1" || planned.Env["V_FILE2"] != "file2" || planned.Env["V_FLAG"] != "cli-flag" {
		t.Fatalf("precedence mismatch: %#v", planned.Env)
	}
}

// TestCLIMagicVariablesAndNonStringFieldsOnPlan verifies hostlier.*, git.*, time.*, env.*, and non-string fields end to end.
func TestCLIMagicVariablesAndNonStringFieldsOnPlan(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	sha, shortSHA := initTestGitRepo(t, dir)
	digest := "hostlier.local/artifacts@sha256:" + strings.Repeat("c", 64)
	manifest := `
version: 2
name: svc-${{ hostlier.server }}
swarm: ${{ hostlier.swarm }}
replicas: ${{ var.REPLICAS }}
source:
  image: ` + digest + `
endpoint:
  exposure: public
  port: ${{ var.PORT }}
  route: https://svc.${{ hostlier.domain }}/v1
proxy:
  stripPrefix: ${{ var.STRIP }}
command: ${{ var.CMD }}
configs:
  app:
    mount: /etc/app/info.txt
    mode: ${{ var.MODE }}
    content: |
      sha=${{ git.sha }}
      short=${{ git.short_sha }}
      branch=${{ git.branch }}
      tag=${{ git.tag }}
      utc=${{ time.utc }}
      date=${{ time.date }}
      unix=${{ time.unix }}
env:
  SERVER: ${{ hostlier.server }}
  HOST: ${{ hostlier.host }}
  ARCH: ${{ hostlier.architecture }}
  BUILD_ENV: ${{ env.BUILD_ENV }}
  DEPLOY_UNIX: ${{ time.unix }}
`
	if err := os.WriteFile(filepath.Join(dir, ".hostlier"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	fixedNow := time.Date(2026, 11, 30, 23, 15, 0, 0, time.UTC)
	domainCalls := 0
	var planned model.Project
	f := &varTestClient{
		reply: func(c varTestCall) (any, error) {
			switch {
			case strings.HasSuffix(c.path, "/domains"):
				domainCalls++
				return map[string]any{"domains": []string{"apps.example.com", "alt.example.com"}}, nil
			case strings.HasSuffix(c.path, "/swarms"):
				return []map[string]any{{"name": "core"}}, nil
			case strings.HasSuffix(c.path, "/plans"):
				raw, _ := json.Marshal(c.body.(map[string]any)["spec"])
				_ = json.Unmarshal(raw, &planned)
				return map[string]any{"id": "plan", "fingerprint": "fp", "spec": c.body}, nil
			default:
				return map[string]any{}, nil
			}
		},
	}
	_, err := runVarCLI(
		[]string{
			"app", "plan",
			"--server", "prod",
			"--on", "worker-1",
			"--swarm", "core",
			"--architecture", "arm64",
			"--var", "PORT=8081",
			"--var", "REPLICAS=2",
			"--var", "STRIP=true",
			"--var", `CMD=["/bin/app","--serve"]`,
			"--var", "MODE=0444",
		},
		Options{
			Client:      f,
			Home:        home,
			CWD:         dir,
			Environment: map[string]string{"BUILD_ENV": "release"},
			Now:         func() time.Time { return fixedNow },
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if domainCalls != 1 {
		t.Fatalf("expected 1 /v1/domains call, got %d", domainCalls)
	}
	if planned.Name != "svc-prod" || planned.Swarm != "core" || planned.Port != 8081 || planned.Replicas == nil || *planned.Replicas != 2 {
		t.Fatalf("unexpected resolved project: %+v", planned)
	}
	if planned.Route != "svc.apps.example.com/v1" || planned.Proxy == nil || !planned.Proxy.StripPrefix {
		t.Fatalf("unexpected route/proxy: route=%q proxy=%+v", planned.Route, planned.Proxy)
	}
	if len(planned.Command) != 2 || planned.Command[0] != "/bin/app" || planned.Command[1] != "--serve" {
		t.Fatalf("unexpected command: %#v", planned.Command)
	}
	if planned.Configs["app"].Mode != 0444 {
		t.Fatalf("unexpected mode: %#o", planned.Configs["app"].Mode)
	}
	content := planned.Configs["app"].Content
	for _, want := range []string{
		"sha=" + sha,
		"short=" + shortSHA,
		"branch=main",
		"tag=v2.0.0",
		"utc=2026-11-30T23:15:00Z",
		"date=2026-11-30",
		"unix=1796080500",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("config content missing %q:\n%s", want, content)
		}
	}
	if planned.Env["SERVER"] != "prod" || planned.Env["HOST"] != "worker-1" || planned.Env["ARCH"] != "arm64" || planned.Env["BUILD_ENV"] != "release" || planned.Env["DEPLOY_UNIX"] != "1796080500" {
		t.Fatalf("unexpected resolved env: %#v", planned.Env)
	}
}

// TestCLIInteractiveVariablePromptAndSecrets verifies single prompting, hidden secret prompts, and encrypted upload.
func TestCLIInteractiveVariablePromptAndSecrets(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	digest := "hostlier.local/artifacts@sha256:" + strings.Repeat("d", 64)
	manifest := `
version: 2
name: ${{ var.APP }}
vars:
  APP:
    description: application name
  API_TOKEN:
    secret: true
    description: upstream token
source:
  image: ` + digest + `
endpoint:
  exposure: public
  port: 80
  route: https://${{ var.APP }}.example.com
secrets:
  API_TOKEN: ${{ var.API_TOKEN }}
  SIGNING_KEY: ${{ var.SIGNING_KEY }}
`
	if err := os.WriteFile(filepath.Join(dir, ".hostlier"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}

	// Non-interactive invocation without values must fail with VAR_REQUIRED.
	if _, err := runVarCLI([]string{"validate"}, Options{Home: home, CWD: dir, Environment: map[string]string{}}); err == nil || !strings.Contains(err.Error(), "Missing required variable") {
		t.Fatalf("expected missing variable error offline, got %v", err)
	}

	type promptCall struct {
		question string
		hidden   bool
	}
	var prompts []promptCall
	uploadedSecrets := map[string]string{}
	var planRaw []byte
	f := &varTestClient{
		reply: func(c varTestCall) (any, error) {
			switch {
			case strings.HasPrefix(c.path, "/v1/secrets/"):
				body := c.body.(map[string]any)
				uploadedSecrets[strings.TrimPrefix(c.path, "/v1/secrets/")] = body["value"].(string)
				return map[string]any{"name": "ok", "revision": "1"}, nil
			case c.path == "/v1/plans":
				planRaw, _ = json.Marshal(c.body)
				return map[string]any{"id": "plan", "fingerprint": "fp", "spec": c.body}, nil
			default:
				return map[string]any{}, nil
			}
		},
	}
	_, err := runVarCLI(
		[]string{"plan", "--socket", "/tmp/test.sock"},
		Options{
			Client:      f,
			Home:        home,
			CWD:         dir,
			Environment: map[string]string{},
			Prompt: func(question string, hidden bool) (string, error) {
				prompts = append(prompts, promptCall{question: question, hidden: hidden})
				switch {
				case strings.Contains(question, "APP"):
					return "orders", nil
				case strings.Contains(question, "API_TOKEN"):
					return "$secret-token-value", nil
				case strings.Contains(question, "SIGNING_KEY"):
					return "signing-secret-value", nil
				default:
					return "", nil
				}
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	// APP is referenced twice in .hostlier but must only prompt once.
	if len(prompts) != 3 {
		t.Fatalf("expected 3 prompts, got %+v", prompts)
	}
	if prompts[0].hidden || !strings.Contains(prompts[0].question, "application name") {
		t.Fatalf("unexpected APP prompt: %+v", prompts[0])
	}
	if !prompts[1].hidden || !strings.Contains(prompts[1].question, "upstream token") {
		t.Fatalf("API_TOKEN should prompt hidden with description: %+v", prompts[1])
	}
	if !prompts[2].hidden {
		t.Fatalf("ad-hoc secret-only SIGNING_KEY should prompt hidden: %+v", prompts[2])
	}
	if len(uploadedSecrets) != 2 {
		t.Fatalf("expected 2 uploaded secrets, got %+v", uploadedSecrets)
	}
	seenToken, seenSigning := false, false
	for _, v := range uploadedSecrets {
		if v == "$secret-token-value" {
			seenToken = true
		}
		if v == "signing-secret-value" {
			seenSigning = true
		}
	}
	if !seenToken || !seenSigning {
		t.Fatalf("uploaded secret bytes mismatch: %+v", uploadedSecrets)
	}
	if strings.Contains(string(planRaw), "secret-token-value") || strings.Contains(string(planRaw), "signing-secret-value") {
		t.Fatalf("plaintext secret leaked into plan request: %s", planRaw)
	}
}

// TestCLIValidateOfflineWithDomainAndUnsupportedCommandFlags verifies offline --domain validation and flag guards.
func TestCLIValidateOfflineWithDomainAndUnsupportedCommandFlags(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	digest := "hostlier.local/artifacts@sha256:" + strings.Repeat("e", 64)
	manifest := `
version: 2
name: demo
source:
  image: ` + digest + `
endpoint:
  exposure: public
  port: ${{ var.PORT }}
  route: https://demo.${{ hostlier.domain }}
`
	if err := os.WriteFile(filepath.Join(dir, ".hostlier"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	f := &varTestClient{}
	out, err := runVarCLI(
		[]string{"validate", "--var", "PORT=8080", "--domain", "apps.example.com", "--json"},
		Options{Client: f, Home: home, CWD: dir, Environment: map[string]string{}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 0 || !strings.Contains(out, `"valid":true`) {
		t.Fatalf("unexpected offline validate result: calls=%v out=%s", f.calls, out)
	}
	if _, err := runVarCLI([]string{"list", "--var", "A=1"}, Options{Client: f, Home: home, CWD: dir}); err == nil {
		t.Fatal("expected --var to be rejected on list")
	}
}

// TestCLISidecarAttachWithVars verifies --var works when attaching a templated sidecar file.
func TestCLISidecarAttachWithVars(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	digest := "hostlier.local/artifacts@sha256:" + strings.Repeat("f", 64)
	member := `
version: 2
workload: worker
source:
  image: ` + digest + `
health:
  exec: ${{ var.HEALTH_CMD }}
required: ${{ var.REQUIRED }}
`
	memberPath := filepath.Join(dir, ".hostlier.worker")
	if err := os.WriteFile(memberPath, []byte(member), 0600); err != nil {
		t.Fatal(err)
	}
	var planned model.Project
	f := &varTestClient{
		reply: func(c varTestCall) (any, error) {
			switch {
			case c.method == "GET" && c.path == "/v1/apps/demo":
				return map[string]any{
					"spec": model.Project{
						Version: 2,
						Name:    "demo",
						Source:  &model.Source{Image: digest},
						Endpoint: &model.Endpoint{
							Exposure: "public",
							Port:     80,
							Route:    "demo.example.com",
						},
					},
				}, nil
			case c.path == "/v1/plans":
				raw, _ := json.Marshal(c.body.(map[string]any)["spec"])
				_ = json.Unmarshal(raw, &planned)
				return map[string]any{"id": "plan", "fingerprint": "fp", "spec": c.body}, nil
			case strings.HasSuffix(c.path, "/apply"):
				return map[string]any{"operationId": "op-1"}, nil
			case strings.HasPrefix(c.path, "/v1/operations/"):
				return map[string]any{"id": "op-1", "status": "succeeded"}, nil
			default:
				return map[string]any{}, nil
			}
		},
	}
	_, err := runVarCLI(
		[]string{"sidecar", "attach", "demo", "--name", "worker", "--file", memberPath, "--var", `HEALTH_CMD=["/bin/true"]`, "--var", "REQUIRED=false", "--socket", "/tmp/test.sock", "--detach"},
		Options{
			Client: f,
			Home:   home,
			CWD:    dir,
			Prompt: func(question string, _ bool) (string, error) { return "y", nil },
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	worker, ok := planned.Sidecars["worker"]
	if !ok || worker.Required == nil || *worker.Required || worker.Health == nil || len(worker.Health.Exec) != 1 || worker.Health.Exec[0] != "/bin/true" {
		t.Fatalf("unexpected sidecar plan: %+v", worker)
	}
}

// initTestGitRepo creates a local git commit and exact tag for git.* magic variable tests.
func initTestGitRepo(t *testing.T, dir string) (string, string) {
	t.Helper()
	runGit := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "initial")
	runGit("tag", "v2.0.0")
	return runGit("rev-parse", "HEAD"), runGit("rev-parse", "--short=7", "HEAD")
}
