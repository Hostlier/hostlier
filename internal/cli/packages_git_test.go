package cli

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"hostlier/internal/client"
	"hostlier/internal/gitpackages"
	"hostlier/internal/packageexec"
)

// cliGitFixture commits a catalog and real Linux ARM64 executable for end-to-end CLI routing tests.
func cliGitFixture(t *testing.T) (string, []byte) {
	t.Helper()
	root := t.TempDir()
	binary := filepath.Join(root, "package")
	build := exec.Command("go", "build", "-o", binary, "../packageexec/testdata/nativefixture")
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0")
	// Server-target builds must not depend on the CLI host's native architecture.
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatal(err, string(output))
	}
	data, err := os.ReadFile(binary)
	// A real binary is required to exercise both transport and executable-format checks.
	if err != nil {
		t.Fatal(err)
	}
	manifest := gitpackages.Manifest{Version: 1, Packages: []gitpackages.Package{{Name: "postgres", Artifacts: []gitpackages.Artifact{{OS: "linux", Arch: "arm64", Path: "package", SHA256: packageexec.Digest(data)}}}}}
	raw, _ := json.Marshal(manifest)
	// The catalog is a tracked source file rather than provider API metadata.
	if err = os.WriteFile(filepath.Join(root, "hostlier-packages.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	commands := [][]string{{"init", "-q"}, {"config", "user.name", "CLI Test"}, {"config", "user.email", "cli@example.invalid"}, {"add", "hostlier-packages.json", "package"}, {"commit", "-qm", "fixture"}, {"tag", "v1"}}
	// Repository setup uses explicit Git argument arrays, never shell interpolation.
	for _, args := range commands {
		command := exec.Command("git", args...)
		command.Dir = root
		// Fail fixture construction before testing production source operations.
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatal(err, string(output))
		}
	}
	return (&url.URL{Scheme: "file", Path: root}).String(), data
}

// TestGitRepositoryDiscoveryAndRemoteInstall exercises provider-independent Git catalogs through actual CLI commands.
func TestGitRepositoryDiscoveryAndRemoteInstall(t *testing.T) {
	source, data := cliGitFixture(t)
	options := Options{Home: t.TempDir()}
	output, err := invoke([]string{"package", "available", "--repository", source}, "", options)
	// Discovery uses Git HEAD without any GitHub API fixture or controller connection.
	if err != nil {
		t.Fatal(err)
	}
	var catalog packageexec.Catalog
	// The returned commit can be copied directly into a subsequent pinned install command.
	if json.Unmarshal([]byte(output), &catalog) != nil || len(catalog.Packages) != 1 || len(catalog.Version) != 40 {
		t.Fatal(output)
	}
	remote, uploaded := packageRemoteFixture(t, data)
	options.Client = remote
	output, err = invoke([]string{"package", "install", "postgres", "--repository", source, "--version", catalog.Version, "--server", "production"}, "", options)
	// The source-neutral transfer preserves controller approval and artifact identity checks.
	if err != nil || uploaded.Len() != len(data) || !strings.Contains(output, packageexec.Digest(data)) {
		t.Fatal(err, output)
	}
	request := remote.approval.pending.body.(packageexec.InstallRequest)
	// The approved provenance must retain the Git URL and exact source commit.
	if request.Source.Repository != source || request.Source.Version != catalog.Version {
		t.Fatal(request.Source)
	}
}

// TestRepositoryArtifactAuthenticationIsScoped prevents a catalog from exporting source credentials to arbitrary hosts.
func TestRepositoryArtifactAuthenticationIsScoped(t *testing.T) {
	cases := []struct {
		source        string
		authenticated bool
	}{
		{"https://api.github.com/repos/Usefused/hostlier-packages/releases/assets/123", true},
		{"https://api.github.com/repos/Hostlier/hostlier-packages/releases/assets/123", true},
		{"https://api.github.com/repos/another/packages/releases/assets/123", false},
		{"https://api.github.com/user", false},
		{"https://artifacts.example.test/package", false},
		{"https://api.github.com.example.test/repos/Usefused/hostlier-packages/releases/assets/123", false},
	}
	// Only exact asset endpoints for the selected source repository can receive the local GitHub token.
	for _, tc := range cases {
		transport := repositoryArtifactTransport{repository: "Hostlier/hostlier-packages", token: "fixture-secret"}
		// Assert the actual outgoing request rather than only the path predicate.
		transport.base = packageTransport(func(r *http.Request) (*http.Response, error) {
			// Generic artifact sources must never inherit GitHub credentials.
			if (r.Header.Get("Authorization") == "Bearer fixture-secret") != tc.authenticated {
				t.Fatal("incorrect credential scope", tc.source)
			}
			// A pinned old catalog is sent directly to its current owner without a redirect.
			if tc.authenticated && r.URL.Path != "/repos/Hostlier/hostlier-packages/releases/assets/123" {
				t.Fatal("old asset URL was not canonicalized")
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(""))}, nil
		})
		request, _ := http.NewRequestWithContext(context.Background(), "GET", tc.source, nil)
		response, err := transport.RoundTrip(request)
		// Source headers remain unchanged after credential injection into the private request copy.
		if err != nil || request.Header.Get("Authorization") != "" || request.URL.String() != tc.source {
			t.Fatal(err)
		}
		response.Body.Close()
	}
}

// TestRepositoryArtifactRetriesAnonymouslyOnExpiredToken verifies public catalogs survive a stale local GitHub token while private repos keep 401.
func TestRepositoryArtifactRetriesAnonymouslyOnExpiredToken(t *testing.T) {
	url := "https://api.github.com/repos/Hostlier/hostlier-packages/releases/assets/123"
	// Public assets should succeed when the anonymous retry returns a redirect or OK response.
	checkArtifactExpiredTokenRetry(t, url, http.StatusFound, http.StatusFound)
	// Private assets returning 404 anonymously should preserve the original 401 bad-credentials status.
	checkArtifactExpiredTokenRetry(t, url, http.StatusNotFound, http.StatusUnauthorized)
}

// checkArtifactExpiredTokenRetry exercises one authenticated 401 followed by an unauthenticated retry.
func checkArtifactExpiredTokenRetry(t *testing.T, source string, anonymousStatus, wantStatus int) {
	t.Helper()
	calls := 0
	transport := repositoryArtifactTransport{repository: "Hostlier/hostlier-packages", token: "expired-token"}
	// Return 401 for the stale bearer token and the configured status for the anonymous fallback.
	transport.base = packageTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		// Reject stale tokens on the first attempt and serve the anonymous response on the second.
		if r.Header.Get("Authorization") == "Bearer expired-token" {
			return &http.Response{StatusCode: http.StatusUnauthorized, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		// Anonymous fallback must omit the Authorization header completely.
		if r.Header.Get("Authorization") != "" {
			t.Fatalf("unexpected authorization on retry: %q", r.Header.Get("Authorization"))
		}
		return &http.Response{StatusCode: anonymousStatus, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	request, _ := http.NewRequestWithContext(context.Background(), "GET", source, nil)
	response, err := transport.RoundTrip(request)
	// Both authenticated and anonymous attempts must execute and yield the expected final status.
	if err != nil || calls != 2 || response.StatusCode != wantStatus {
		t.Fatalf("unexpected retry outcome: err=%v calls=%d status=%d want=%d", err, calls, response.StatusCode, wantStatus)
	}
	response.Body.Close()
}

// TestGitSourceFlagsRejectAmbiguousInstallIntent prevents URL and provider-coordinate mixing.
func TestGitSourceFlagsRejectAmbiguousInstallIntent(t *testing.T) {
	cases := [][]string{
		{"package", "available", "--repository", "https://git.example.test/repo.git", "--github", "owner/repo"},
		{"package", "available", "--local"},
		{"package", "install", "postgres", "--repository", "https://git.example.test/repo.git", "--file", "binary", "--version", "v1"},
		{"package", "install", "postgres", "--file", "binary", "--version", "v1"},
		{"package", "install", "postgres", "--server", "production", "--local"},
		{"package", "install", "postgres", "--server", "production", "--state-dir", "/tmp/state"},
		{"status", "--local"},
	}
	// Invalid intent must fail before invoking Git, downloading or contacting a controller.
	for _, args := range cases {
		_, err := invoke(args, "", Options{Home: t.TempDir()})
		// No conflicting source selection can become an implicit local installation.
		if err == nil {
			t.Fatal("ambiguous flags accepted", args)
		}
	}
}

// TestPackageInstallDefaultsVersionToHEADAndRoutesToCurrentServer verifies zero-flag catalog and default-profile routing.
func TestPackageInstallDefaultsVersionToHEADAndRoutesToCurrentServer(t *testing.T) {
	source, data := cliGitFixture(t)
	home := t.TempDir()
	// Save one connected profile so omitting --server selects it automatically.
	if err := client.NewStore(home).Save("production", "https://controller.example.com", "client-1", "token"); err != nil {
		t.Fatal(err)
	}
	commit := resolvedCatalogCommit(t, home, source)
	// Omitting both --version and --server resolves HEAD to the exact commit and installs on profiles.Current.
	remote, uploaded := packageRemoteFixture(t, data)
	output, err := invoke([]string{"package", "install", "postgres", "--repository", source}, "", Options{Home: home, Client: remote})
	// The default install path must transfer the verified bytes and print the digest.
	if err != nil || uploaded.Len() != len(data) || !strings.Contains(output, packageexec.Digest(data)) {
		t.Fatal(err, output)
	}
	request := remote.approval.pending.body.(packageexec.InstallRequest)
	// Approval provenance must bind to the resolved HEAD commit rather than an empty version.
	if request.Source.Repository != source || request.Source.Version != commit {
		t.Fatal("expected resolved HEAD commit provenance", request.Source)
	}
	checkDefaultServerInventoryAndLocalOverride(t, home, data)
}

// resolvedCatalogCommit queries discovery once to obtain the expected HEAD commit SHA.
func resolvedCatalogCommit(t *testing.T, home, source string) string {
	t.Helper()
	output, err := invoke([]string{"package", "available", "--repository", source}, "", Options{Home: home})
	// Discovery must succeed before verifying pinned installation provenance.
	if err != nil {
		t.Fatal(err)
	}
	var catalog packageexec.Catalog
	// Discovery must resolve HEAD to a 40-character commit SHA.
	if json.Unmarshal([]byte(output), &catalog) != nil || len(catalog.Version) != 40 {
		t.Fatal(output)
	}
	return catalog.Version
}

// checkDefaultServerInventoryAndLocalOverride checks list/describe default routing, --local override, and worker host rejection.
func checkDefaultServerInventoryAndLocalOverride(t *testing.T, home string, data []byte) {
	t.Helper()
	inventoryRemote := &fakeClient{}
	// Serve only installed inventory and description endpoints for the connected default profile.
	inventoryRemote.reply = func(c call) (any, error) {
		// Dispatch only the expected read-only package administration paths.
		switch c.path {
		// Installed package list uses the controller inventory route.
		case "/v1/packages":
			return []packageexec.Installation{{Name: "postgres", Digest: packageexec.Digest(data)}}, nil
		// Installed package describe queries the named remote package.
		case "/v1/packages/postgres/describe":
			return map[string]any{"name": "postgres", "version": 1}, nil
		// Any other route indicates unexpected remote activity.
		default:
			t.Fatalf("unexpected remote path %s", c.path)
			return nil, nil
		}
	}
	listOut, err := invoke([]string{"package", "list"}, "", Options{Home: home, Client: inventoryRemote})
	// Unqualified list should query the connected default controller.
	if err != nil || !strings.Contains(listOut, "postgres") {
		t.Fatal(err, listOut)
	}
	descOut, err := invoke([]string{"package", "describe", "postgres"}, "", Options{Home: home, Client: inventoryRemote})
	// Unqualified describe should query the connected default controller.
	if err != nil || !strings.Contains(descOut, "postgres") {
		t.Fatal(err, descOut)
	}
	checkLocalOverrideAndEnrolledHostRejection(t, home)
}

// checkLocalOverrideAndEnrolledHostRejection verifies --local stays offline and fleet host selections fail closed.
func checkLocalOverrideAndEnrolledHostRejection(t *testing.T, home string) {
	t.Helper()
	state := filepath.Join(t.TempDir(), "state")
	untouched := &fakeClient{}
	localList, err := invoke([]string{"package", "list", "--local", "--state-dir", state}, "", Options{Home: home, Client: untouched})
	// --local must read local storage without issuing any controller requests.
	if err != nil || strings.TrimSpace(localList) != "[]" || len(untouched.calls) != 0 {
		t.Fatalf("expected local inventory without remote calls: err=%v out=%q calls=%d", err, localList, len(untouched.calls))
	}
	// Select an enrolled worker host on the current profile to verify fleet proxy rejection.
	if err := client.NewStore(home).UseHost("production", "worker-1"); err != nil {
		t.Fatal(err)
	}
	// Enrolled worker selections must not silently install onto or list the master controller.
	if _, err := invoke([]string{"package", "list"}, "", Options{Home: home, Client: untouched}); err == nil || len(untouched.calls) != 0 {
		t.Fatalf("expected enrolled host rejection before connecting: err=%v calls=%d", err, len(untouched.calls))
	}
}

// TestBarePackageInstallSelectsOfficialCatalog verifies bare `package install NAME` validates and targets Hostlier/hostlier-packages.
func TestBarePackageInstallSelectsOfficialCatalog(t *testing.T) {
	t.Setenv("GH_TOKEN", "should-not-be-used-for-public-catalog")
	parsed, err := parseInvocation([]string{"package", "install", "postgres"})
	// Bare install arguments must parse without requiring source or version flags.
	if err != nil {
		t.Fatal(err)
	}
	s := newSession(context.Background(), parsed, strings.NewReader(""), io.Discard, io.Discard, Options{Home: t.TempDir()})
	// Validation must accept bare install and default to the official Git catalog.
	if err := s.validatePackageInstall(); err != nil {
		t.Fatalf("bare package install rejected: %v", err)
	}
	// The default catalog URL must remain bound to Hostlier/hostlier-packages.
	if got := s.packageRepository(); got != officialPackageCatalog {
		t.Fatalf("expected default catalog %q, got %q", officialPackageCatalog, got)
	}
	transport, ok := s.gitClient().HTTP.Transport.(repositoryArtifactTransport)
	// Official public catalog downloads must not read or attach local GitHub tokens.
	if !ok || transport.token != "" {
		t.Fatalf("expected empty token for official public catalog, got %+v", transport)
	}
	// Official public GitHub API clients must also stay unauthenticated.
	if got := s.githubClient("Hostlier/hostlier-packages").Token; got != "" {
		t.Fatalf("expected empty GitHub API token for official public catalog, got %q", got)
	}
	// Custom GitHub repositories still read local credentials for private access.
	if got := s.githubClient("acme/private-packages").Token; got != "should-not-be-used-for-public-catalog" {
		t.Fatalf("expected local token for custom GitHub repository, got %q", got)
	}
}
