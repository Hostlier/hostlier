package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"hostlier/internal/gitpackages"
	"hostlier/internal/packageexec"
)

// pullRoundTripFunc injects HTTP responses for controller package pull unit tests.
type pullRoundTripFunc func(*http.Request) (*http.Response, error)

// RoundTrip implements isolated HTTP fixture responses for controller package pull tests.
func (f pullRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestControllerPackagePullStagesAndApproves verifies controller-side HTTPS catalog pull, auth secret use, and activation.
func TestControllerPackagePullStagesAndApproves(t *testing.T) {
	f := newHumanFixture(t)
	root, err := filepath.EvalSymlinks(f.c.opts.StateDir)
	// Canonical paths satisfy the installer's ancestry protection on macOS temp dirs.
	if err != nil {
		t.Fatal(err)
	}
	f.c.opts.StateDir = root
	data := buildNativePackageFixture(t)
	commit := strings.Repeat("c", 40)
	// Store a private token on the controller to verify --auth-secret decryption and header scoping.
	encrypted, err := f.c.store.Encrypt("controller-gh-token")
	// Secret encryption must succeed before populating fixture controller state.
	if err != nil {
		t.Fatal(err)
	}
	f.c.state.Secrets["pkg-token"] = &Secret{Current: "v1", Revisions: map[string]string{"v1": encrypted}}
	f.c.opts.PackageHTTPClient = &http.Client{Transport: catalogPullTransport(t, commit, data, "controller-gh-token")}

	status, result := humanHTTP(t, f.c, false, "POST", "/v1/packages/pull", map[string]any{
		"name":       "postgres",
		"repository": "https://github.com/acme/private-packages.git",
		"authSecret": "secret://pkg-token",
	}, f.token, "")
	// Pull must stage inert bytes and return exact InstallRequest metadata without leaking the token.
	if status != 200 || result["digest"] != packageexec.Digest(data) {
		t.Fatalf("controller package pull failed: status=%d result=%+v", status, result)
	}
	target := filepath.Join(f.c.opts.StateDir, "packages", "postgres")
	// Staging alone must never activate an executable before human approval.
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("package activated before approval")
	}
	var installReq packageexec.InstallRequest
	raw, _ := json.Marshal(result)
	_ = json.Unmarshal(raw, &installReq)
	// Approval and execution activate the controller-staged binary cleanly.
	approval := f.propose(t, "POST", "/v1/packages", installReq)
	checkPackageApproval(t, f, approval, installReq, data, target)
}

// TestControllerPackagePullRejectsMissingSecretAndSSRF checks fail-closed secret lookup and SSRF dial guards.
func TestControllerPackagePullRejectsMissingSecretAndSSRF(t *testing.T) {
	f := newHumanFixture(t)
	status, result := humanHTTP(t, f.c, false, "POST", "/v1/packages/pull", map[string]any{
		"name":       "postgres",
		"authSecret": "missing-token",
	}, f.token, "")
	// Missing controller auth secrets must fail immediately with SECRET_NOT_FOUND.
	if status != 400 || result["error"].(map[string]any)["code"] != "SECRET_NOT_FOUND" {
		t.Fatalf("expected SECRET_NOT_FOUND, got status=%d result=%+v", status, result)
	}
	status, result = humanHTTP(t, f.c, false, "POST", "/v1/packages/pull", map[string]any{
		"name":       "postgres",
		"repository": "https://git.example.com/team/packages.git",
	}, f.token, "")
	// Non-GitHub Git hosts return PACKAGE_PULL_UNSUPPORTED so the CLI falls back to local Git upload.
	if status != 400 || result["error"].(map[string]any)["code"] != "PACKAGE_PULL_UNSUPPORTED" {
		t.Fatalf("expected PACKAGE_PULL_UNSUPPORTED, got status=%d result=%+v", status, result)
	}
	// SSRF dialer must block loopback destinations before establishing any connection.
	if _, err := safePackageHTTPDial(context.Background(), "tcp", "127.0.0.1:443"); err == nil {
		t.Fatal("loopback IP accepted by safePackageHTTPDial")
	}
	// Platform endpoint must advertise 1 MiB chunk capacity for fast fallback uploads.
	status, platform := humanHTTP(t, f.c, false, "GET", "/v1/packages/platform", nil, f.token, "")
	// Clients rely on maxChunkBytes to negotiate 1 MiB uploads on upgraded controllers.
	if status != 200 || int(platform["maxChunkBytes"].(float64)) != packageexec.ChunkBytes {
		t.Fatalf("unexpected platform chunk capability: status=%d body=%+v", status, platform)
	}
}

// buildNativePackageFixture compiles a tiny real executable for the controller host platform.
func buildNativePackageFixture(t *testing.T) []byte {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "native-package")
	command := exec.Command("go", "build", "-o", binary, "../packageexec/testdata/nativefixture")
	// Native ELF/Mach-O headers exercise real platform verification during staging.
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, output)
	}
	data, err := os.ReadFile(binary)
	// Fixture read failure must fail test setup directly.
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// catalogPullTransport serves deterministic GitHub commits, manifest, and raw binary responses.
func catalogPullTransport(t *testing.T, commit string, data []byte, wantToken string) pullRoundTripFunc {
	t.Helper()
	manifest := gitpackages.Manifest{Version: 1, Packages: []gitpackages.Package{{
		Name: "postgres",
		Artifacts: []gitpackages.Artifact{{
			OS:     runtime.GOOS,
			Arch:   runtime.GOARCH,
			Path:   "binaries/hostlier-postgres",
			SHA256: packageexec.Digest(data),
		}},
	}}}
	rawManifest, _ := json.Marshal(manifest)
	// Validate expected endpoints and bearer authentication on every outbound controller request.
	return func(r *http.Request) (*http.Response, error) {
		// Private repository requests must carry the decrypted controller secret.
		if r.Header.Get("Authorization") != "Bearer "+wantToken {
			t.Fatalf("missing or wrong Authorization header on %s", r.URL.String())
		}
		var body []byte
		// Route only the expected GitHub commit, manifest, and raw blob paths.
		switch r.URL.String() {
		// Resolve HEAD to the fixture commit SHA.
		case "https://api.github.com/repos/acme/private-packages/commits/HEAD":
			body = []byte(`{"sha":"` + commit + `"}`)
		// Serve the pinned root catalog manifest.
		case "https://raw.githubusercontent.com/acme/private-packages/" + commit + "/hostlier-packages.json":
			body = rawManifest
		// Serve the tracked binary blob at the pinned commit.
		case "https://raw.githubusercontent.com/acme/private-packages/" + commit + "/binaries/hostlier-postgres":
			body = data
		// Reject any unexpected URL lookup.
		default:
			t.Fatalf("unexpected pull URL: %s", r.URL.String())
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body))}, nil
	}
}
