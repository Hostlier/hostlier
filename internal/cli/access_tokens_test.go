package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hostlier/internal/client"
)

type stubRequester struct {
	handler func(method, path string, body any) (any, error)
}

func (s *stubRequester) Request(_ context.Context, method, path string, body, out any) error {
	res, err := s.handler(method, path, body)
	if err != nil {
		return err
	}
	if out != nil && res != nil {
		raw, _ := json.Marshal(res)
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (s *stubRequester) Watch(_ context.Context, _ string, _ func(string, []byte) error) error {
	return nil
}

func TestAccessTokenCreateOutputFileAndCredentialStdinConnect(t *testing.T) {
	dir := t.TempDir()
	outFile := filepath.Join(dir, "sdk-cred.json")
	var gotBody map[string]any
	stub := &stubRequester{handler: func(method, path string, body any) (any, error) {
		switch method + " " + path {
		case "POST /v1/approvals":
			raw, _ := json.Marshal(body)
			var req struct {
				Method string         `json:"method"`
				Path   string         `json:"path"`
				Body   map[string]any `json:"body"`
			}
			_ = json.Unmarshal(raw, &req)
			gotBody = req.Body
			return map[string]any{"id": "apr-1", "status": "approved", "code": "ABCDEF0123456789"}, nil
		case "POST /v1/approvals/apr-1/execute":
			return map[string]any{
				"clientId":      "cli-abc",
				"grantId":       "gr-1",
				"name":          "minion-agent",
				"controllerUrl": "https://hostlier.example.com",
				"credential":    "device-v1:eyJ0b2tlbiI6InRva2VuIiwicHJpdmF0ZUtleSI6ImtleSJ9",
				"access":        "actions",
				"preset":        "fused-deployer",
			}, nil
		case "GET /v1/authorizations/self":
			return map[string]any{"active": true, "clientId": "cli-abc"}, nil
		}
		t.Fatalf("unexpected request: %s %s", method, path)
		return nil, nil
	}}

	home1 := filepath.Join(dir, "home1")
	store := client.NewStore(home1)
	if err := store.SaveEnrollment("default", "https://hostlier.example.com", "owner-1", "device-v1:owner", client.Enrollment{Method: "browser"}); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	err := RunWithOptions(context.Background(), []string{
		"access", "token", "create",
		"--name", "minion-agent",
		"--preset", "fused-deployer",
		"--app-prefix", "minion-",
		"--max-apps", "4",
		"--for", "30d",
		"--unlimited",
		"--output", outFile,
	}, strings.NewReader(""), &stdout, &stderr, Options{Home: home1, Client: stub})
	if err != nil {
		t.Fatalf("access token create failed: %v", err)
	}
	if gotBody["preset"] != "fused-deployer" || gotBody["appPrefix"] != "minion-" || gotBody["unlimitedUses"] != true {
		t.Fatalf("unexpected token request body: %+v", gotBody)
	}
	if strings.Contains(stdout.String(), "device-v1:") {
		t.Fatalf("stdout should not expose raw credential when --output is set")
	}
	credJSON, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}

	// Pipe the generated SDK JSON straight into `hostlier connect --credential-stdin` on another device!
	home2 := filepath.Join(dir, "home2")
	store2 := client.NewStore(home2)
	stdout.Reset()
	stderr.Reset()
	err = RunWithOptions(context.Background(), []string{
		"connect", "https://hostlier.example.com",
		"--name", "agent-box",
		"--credential-stdin",
	}, bytes.NewReader(credJSON), &stdout, &stderr, Options{Home: home2, Client: stub})
	if err != nil {
		t.Fatalf("connect --credential-stdin failed: %v", err)
	}
	saved, err := store2.Get("agent-box")
	if err != nil || saved.URL != "https://hostlier.example.com" || !strings.HasPrefix(saved.Token, "device-v1:") {
		t.Fatalf("saved credential profile mismatch: %+v %v", saved, err)
	}
}
