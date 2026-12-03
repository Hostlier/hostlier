package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"hostlier/internal/githubpackages"
	"hostlier/internal/model"
	"hostlier/internal/packageexec"
)

// packageTransport serves GitHub fixtures through the actual HTTP client interface.
type packageTransport func(*http.Request) (*http.Response, error)

// RoundTrip implements HTTP fixture responses.
func (f packageTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestRemotePackageUsesServerArchitectureAndApproval transfers a Linux executable from any CLI host.
func TestRemotePackageUsesServerArchitectureAndApproval(t *testing.T) {
	root := t.TempDir()
	binary := filepath.Join(root, "package")
	build := exec.Command("go", "build", "-o", binary, "../packageexec/testdata/nativefixture")
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0")
	// A real cross-compiled binary distinguishes the server target from the test machine.
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatal(err, string(output))
	}
	data, err := os.ReadFile(binary)
	// Build output is required before exercising release transport.
	if err != nil {
		t.Fatal(err)
	}
	github := packageGitHubFixture(t, data)
	remote, uploaded := packageRemoteFixture(t, data)
	output, err := invoke([]string{"package", "install", "postgres", "--github", "Hostlier/hostlier-packages", "--version", "v0.1.0", "--server", "production"}, "", Options{Home: root, Client: remote, GitHub: github})
	// The CLI must wait for the simulated independent approval and print the installed identity.
	if err != nil || !strings.Contains(output, packageexec.Digest(data)) {
		t.Fatal(err, output)
	}
	// The retained bytes and pending exact request must match the requested artifact.
	if !bytes.Equal(uploaded.Bytes(), data) || remote.approval.pending.path != "/v1/packages" {
		t.Fatal("incorrect transfer or approval")
	}
	checkRemoteGitHubDefaultLatest(t, root, data)
	checkRemotePlatformRejection(t, root, binary)
}

// checkRemoteGitHubDefaultLatest verifies omitting --version with --github resolves latest and pins its concrete tag.
func checkRemoteGitHubDefaultLatest(t *testing.T, home string, data []byte) {
	t.Helper()
	github := githubpackages.New("private-test-token")
	// Serve the latest release metadata and exact asset bytes without opening a network socket.
	github.HTTP.Transport = packageTransport(func(r *http.Request) (*http.Response, error) {
		var raw []byte
		// Route only the expected latest-release and asset API paths.
		switch r.URL.Path {
		// Omitting --version must query the latest published release endpoint.
		case "/repos/Hostlier/hostlier-packages/releases/latest":
			raw, _ = json.Marshal(map[string]any{"tag_name": "v0.2.0", "assets": []any{map[string]any{"id": 2, "name": "hostlier-postgres-linux-arm64", "size": len(data), "digest": "sha256:" + packageexec.Digest(data)}}})
		// Asset download must use the release's exact API asset identifier.
		case "/repos/Hostlier/hostlier-packages/releases/assets/2":
			raw = data
		// Unexpected paths indicate incorrect release selection.
		default:
			t.Fatalf("unexpected GitHub path %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(raw))}, nil
	})
	remote, uploaded := packageRemoteFixture(t, data)
	output, err := invoke([]string{"package", "install", "postgres", "--github", "Hostlier/hostlier-packages", "--server", "production"}, "", Options{Home: home, Client: remote, GitHub: github})
	// The CLI must transfer verified bytes and print the installed digest.
	if err != nil || !bytes.Equal(uploaded.Bytes(), data) || !strings.Contains(output, packageexec.Digest(data)) {
		t.Fatal(err, output)
	}
	request := remote.approval.pending.body.(packageexec.InstallRequest)
	// Approval provenance must record the resolved release tag instead of latest or empty.
	if request.Source.Version != "v0.2.0" {
		t.Fatalf("expected resolved release tag v0.2.0, got %+v", request.Source)
	}
}

// packageGitHubFixture verifies release selection uses the reported Linux arm64 platform.
func packageGitHubFixture(t *testing.T, data []byte) *githubpackages.Client {
	t.Helper()
	client := githubpackages.New("private-test-token")
	// Only the exact server-platform release asset is available in this repository fixture.
	client.HTTP.Transport = packageTransport(func(r *http.Request) (*http.Response, error) {
		var raw []byte
		// Wrong tags or asset identifiers cannot silently download another binary.
		switch r.URL.Path {
		// Supply an arm64 artifact even when the CLI runs on Darwin or amd64.
		case "/repos/Hostlier/hostlier-packages/releases/tags/v0.1.0":
			raw, _ = json.Marshal(map[string]any{"tag_name": "v0.1.0", "assets": []any{map[string]any{"id": 1, "name": "hostlier-postgres-linux-arm64", "size": len(data), "digest": "sha256:" + packageexec.Digest(data)}}})
		// Asset bytes are downloaded by GitHub API identity.
		case "/repos/Hostlier/hostlier-packages/releases/assets/1":
			raw = data
		// Extra lookups indicate incorrect release selection.
		default:
			t.Fatalf("unexpected GitHub path %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(raw))}, nil
	})
	return client
}

// packageRemoteFixture records bounded chunks and exposes only the server platform and approved installation.
func packageRemoteFixture(t *testing.T, data []byte) (*fakeClient, *bytes.Buffer) {
	t.Helper()
	var uploaded bytes.Buffer
	remote := &fakeClient{}
	// The approval fixture executes only after the CLI proposes its retained exact intent.
	remote.reply = func(c call) (any, error) {
		raw, _ := json.Marshal(c.body)
		// GitHub credentials and local paths must never cross the controller transport.
		if bytes.Contains(raw, []byte("private-test-token")) {
			t.Fatal("credential sent to server")
		}
		// Preparation and activation have separate endpoints and permissions.
		switch {
		// Simulate an older controller without /v1/packages/pull to exercise verified fallback upload.
		case c.path == "/v1/packages/pull":
			return nil, model.Err("NOT_FOUND", "Endpoint not found")
		// Platform discovery precedes asset selection.
		case c.path == "/v1/packages/platform":
			return packageexec.Platform{OS: "linux", Arch: "arm64"}, nil
		// Chunks must arrive in order with bounded sizes.
		case strings.HasPrefix(c.path, "/v1/package-uploads/"):
			body := c.body.(map[string]any)
			chunk := body["data"].([]byte)
			// Invalid cursor or unbounded transfer would make retries unsafe.
			if body["offset"].(int) != uploaded.Len() || len(chunk) > packageexec.ChunkBytes {
				t.Fatal("invalid upload chunk")
			}
			uploaded.Write(chunk)
			return map[string]int{"offset": uploaded.Len()}, nil
		// The proposal retains typed integrity metadata until execution.
		case c.path == "/v1/packages":
			request := c.body.(packageexec.InstallRequest)
			return packageexec.Installation{Name: request.Name, Digest: request.Digest}, nil
		}
		return nil, fmt.Errorf("unexpected controller path %s", c.path)
	}
	return remote, &uploaded
}

// checkRemotePlatformRejection ensures local-file transfers also respect the server platform.
func checkRemotePlatformRejection(t *testing.T, home, binary string) {
	t.Helper()
	remote := &fakeClient{}
	// A different server architecture must abort before uploading any bytes.
	remote.reply = func(c call) (any, error) { return packageexec.Platform{OS: "linux", Arch: "amd64"}, nil }
	_, err := invoke([]string{"package", "install", "postgres", "--file", binary, "--server", "other"}, "", Options{Home: home, Client: remote})
	// Exactly the read-only platform discovery should have reached the controller.
	if err == nil || len(remote.calls) != 1 || remote.approval.pending.path != "" {
		t.Fatal("wrong platform uploaded", err)
	}
}

// TestSDKCommandResolvesCommitBeforeInstalling pins the named ref and routes only to a local Go project.
func TestSDKCommandResolvesCommitBeforeInstalling(t *testing.T) {
	root := t.TempDir()
	sha := strings.Repeat("a", 40)
	github := githubpackages.New("test-token")
	// Resolve the tag through the same API used in production.
	github.HTTP.Transport = packageTransport(func(r *http.Request) (*http.Response, error) {
		// SDK setup cannot resolve another repository or an implicit default branch.
		if r.URL.Path != "/repos/Hostlier/hostlier-packages/commits/v0.1.0" {
			t.Fatal(r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"sha":"` + sha + `"}`))}, nil
	})
	called := false
	options := Options{Home: root, CWD: root, GitHub: github}
	// Observe the immutable revision and project location passed to the Go installer.
	options.InstallSDK = func(_ context.Context, directory, commit, token string) error {
		called = true
		// Relative directories resolve against the invocation rather than global CLI state.
		if directory != filepath.Join(root, "project") || commit != sha || token != "test-token" {
			t.Fatal("incorrect SDK destination")
		}
		return nil
	}
	_, err := invoke([]string{"sdk", "install", "--version", "v0.1.0", "--directory", "project"}, "", options)
	// Successful resolution must invoke exactly the selected local dependency installer.
	if err != nil || !called {
		t.Fatal(err)
	}
}

// TestRemotePackageControllerPullSkipsUpload verifies controller-side staging, --auth-secret, and --upload chunk sizing.
func TestRemotePackageControllerPullSkipsUpload(t *testing.T) {
	digest := strings.Repeat("a", 64)
	remote := &fakeClient{}
	// Serve controller-side pull directly without expecting platform discovery or chunk uploads.
	remote.reply = func(c call) (any, error) {
		// Dispatch only the expected controller-pull staging and approval endpoints.
		switch c.path {
		// Controller pull returns pinned metadata ready for approval.
		case "/v1/packages/pull":
			req := c.body.(packageexec.PullRequest)
			return packageexec.InstallRequest{Name: req.Name, Digest: digest, Size: 1024, Source: packageexec.Source{Repository: officialPackageCatalog, Version: strings.Repeat("b", 40)}}, nil
		// Approval activates the controller-staged digest.
		case "/v1/packages":
			req := c.body.(packageexec.InstallRequest)
			return packageexec.Installation{Name: req.Name, Digest: req.Digest}, nil
		// Any chunk upload or platform call would mean controller pull was bypassed.
		default:
			t.Fatalf("unexpected controller path %s", c.path)
			return nil, nil
		}
	}
	output, err := invoke([]string{"package", "install", "postgres", "--server", "production"}, "", Options{Home: t.TempDir(), Client: remote})
	// Controller pull must complete in one pull + one activation with zero chunk uploads.
	if err != nil || !strings.Contains(output, digest) || len(remote.calls) != 2 {
		t.Fatalf("controller pull failed: err=%v calls=%d out=%s", err, len(remote.calls), output)
	}
	checkControllerPullAuthSecretAndUploadFlag(t)
}

// checkControllerPullAuthSecretAndUploadFlag verifies --auth-secret never falls back locally and --upload negotiates 1 MiB chunks.
func checkControllerPullAuthSecretAndUploadFlag(t *testing.T) {
	t.Helper()
	failing := &fakeClient{}
	// Simulate a missing or invalid controller auth secret failure.
	failing.reply = func(c call) (any, error) {
		// Verify secret:// prefix normalization on the wire.
		if c.path != "/v1/packages/pull" || c.body.(packageexec.PullRequest).AuthSecret != "gh-pat" {
			t.Fatalf("unexpected pull call: %+v", c)
		}
		return nil, model.Err("PACKAGE_PULL", "GitHub returned HTTP 401")
	}
	// Explicit --auth-secret must surface controller failure instead of falling back to laptop credentials.
	if _, err := invoke([]string{"package", "install", "postgres", "--auth-secret", "secret://gh-pat", "--server", "production"}, "", Options{Home: t.TempDir(), Client: failing}); err == nil || len(failing.calls) != 1 {
		t.Fatalf("expected direct failure for --auth-secret: err=%v calls=%d", err, len(failing.calls))
	}
	// Negotiated chunk size must honor controller MaxChunkBytes up to 1 MiB and default to 64 KiB on legacy controllers.
	if packageUploadChunkSize(packageexec.PlatformInfo{}) != packageexec.LegacyChunkBytes || packageUploadChunkSize(packageexec.PlatformInfo{MaxChunkBytes: packageexec.ChunkBytes}) != packageexec.ChunkBytes {
		t.Fatal("incorrect package upload chunk size negotiation")
	}
}
