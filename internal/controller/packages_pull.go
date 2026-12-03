package controller

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"hostlier/internal/githubpackages"
	"hostlier/internal/gitpackages"
	"hostlier/internal/model"
	"hostlier/internal/packageexec"
)

const officialPackageCatalogURL = "https://github.com/" + githubpackages.DefaultRepository + ".git"

var commitSHAPattern = regexp.MustCompile(`^[a-f0-9]{40}$`)

// pullPackage downloads a verified catalog package on the controller and stages inert bytes for approval.
func (c *Controller) pullPackage(r *http.Request, actor string) (any, error) {
	req, err := decodePackagePullRequest(r)
	// Reject invalid package names or conflicting source selections before reading secrets or dialing out.
	if err != nil {
		return nil, err
	}
	// Bound outbound pull concurrency without blocking status or approval traffic.
	if c.closed || c.packagePulls >= 2 {
		return nil, model.Err("UNAVAILABLE", "Controller package download is busy or shutting down")
	}
	token, err := c.packagePullSecret(req.AuthSecret)
	// Missing or unreadable auth secrets must fail before opening outbound connections.
	if err != nil {
		return nil, err
	}
	timeout := c.opts.LongOperationTimeout
	// Provide a bounded default when tests construct a controller without LongOperationTimeout.
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(r.Context(), min(timeout, 9*time.Minute))
	defer cancel()
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()
	c.packagePulls++
	// Always release the concurrency slot even if the download fails or cancels.
	defer func() { c.packagePulls-- }()
	hadDevice := c.state.Clients[actor] != nil
	target := packagePlatform()
	download, err := c.downloadPackageUnlocked(ctx, req, token, target)
	// Re-verify caller authority before staging bytes after slow network I/O.
	if authErr := c.registryPreparationAuthority(r, actor, hadDevice); authErr != nil {
		return nil, authErr
	}
	// Preserve typed download and platform errors while hiding raw upstream responses or tokens.
	if err != nil {
		return nil, packagePullError(ctx, r.Context(), err)
	}
	// Stage nonexecutable bytes under the actor's identity for subsequent approved installation.
	if _, err := c.packageUploads().Stage(actor, download.Data); err != nil {
		return nil, model.Err("PACKAGE_UPLOAD", err.Error())
	}
	return download.Request, nil
}

// decodePackagePullRequest validates the pull coordinates without touching secrets or the network.
func decodePackagePullRequest(r *http.Request) (packageexec.PullRequest, error) {
	var req packageexec.PullRequest
	// Reject malformed or unknown JSON fields before parsing coordinates.
	if err := decode(r, &req); err != nil {
		return req, err
	}
	// Package name must satisfy the controller's installation naming boundary.
	if !packageexec.ValidName(req.Name) {
		return req, model.Err("INVALID_REQUEST", "Invalid package name")
	}
	// Reject conflicting source transports up front.
	if req.Repository != "" && req.GitHub != "" {
		return req, model.Err("INVALID_REQUEST", "Select either repository or github")
	}
	req.AuthSecret = strings.TrimPrefix(strings.TrimSpace(req.AuthSecret), "secret://")
	// Secret references must match the controller's secret naming rules before lookup.
	if req.AuthSecret != "" && !scopeName.MatchString(req.AuthSecret) {
		return req, model.Err("INVALID_REQUEST", "Invalid authSecret name")
	}
	return req, nil
}

// packagePullSecret decrypts one stored controller secret when explicitly requested for private package pulls.
func (c *Controller) packagePullSecret(name string) (string, error) {
	// Public package pulls require no stored secret lookup.
	if name == "" {
		return "", nil
	}
	secret := c.state.Secrets[name]
	// Missing secrets fail clearly so callers can create them with hostlier secret set.
	if secret == nil || secret.Current == "" {
		return "", model.Err("SECRET_NOT_FOUND", "Auth secret not found on controller")
	}
	value, err := c.store.Decrypt(secret.Revisions[secret.Current])
	// Corrupted or undecryptable secret entries must never become anonymous requests.
	if err != nil {
		return "", model.Err("PACKAGE_PULL", "Cannot read auth secret on controller")
	}
	return strings.TrimSpace(value), nil
}

// downloadPackageUnlocked releases the controller lock while downloading and verifying a package binary.
func (c *Controller) downloadPackageUnlocked(ctx context.Context, req packageexec.PullRequest, token string, target packageexec.Platform) (packageexec.Download, error) {
	c.mu.Unlock()
	defer c.mu.Lock()
	// Explicit GitHub release mode uses the GitHub Releases API directly.
	if req.GitHub != "" {
		return c.pullGitHubRelease(ctx, req, token, target)
	}
	repoURL := req.Repository
	// Default empty repository to the official public Hostlier catalog.
	if repoURL == "" {
		repoURL = officialPackageCatalogURL
	}
	// Validate the catalog URL and version before extracting GitHub coordinates.
	if err := gitpackages.ValidateSelection(repoURL, req.Version); err != nil {
		return packageexec.Download{}, model.Err("INVALID_REQUEST", err.Error())
	}
	repoSlug := githubHTTPSRepository(repoURL)
	// Non-GitHub Git URLs fall back to local Git download + upload on the CLI.
	if repoSlug == "" {
		return packageexec.Download{}, model.Err("PACKAGE_PULL_UNSUPPORTED", "Controller pull supports GitHub HTTPS catalogs and --github releases")
	}
	return c.pullGitHubCatalog(ctx, repoURL, repoSlug, req.Version, req.Name, token, target)
}

// pullGitHubRelease fetches a verified release asset through the SSRF-guarded GitHub client.
func (c *Controller) pullGitHubRelease(ctx context.Context, req packageexec.PullRequest, token string, target packageexec.Platform) (packageexec.Download, error) {
	client := githubpackages.New(token)
	client.HTTP = c.packageHTTPClient()
	download, err := client.Package(ctx, req.GitHub, req.Version, req.Name, target)
	// Wrap upstream release errors under PACKAGE_PULL so callers can distinguish pull failures.
	if err != nil {
		return packageexec.Download{}, model.Err("PACKAGE_PULL", err.Error())
	}
	return download, nil
}

// pullGitHubCatalog fetches a pinned GitHub catalog manifest and native binary over HTTPS without git.
func (c *Controller) pullGitHubCatalog(ctx context.Context, repoURL, repoSlug, version, name, token string, target packageexec.Platform) (packageexec.Download, error) {
	commit, err := c.resolveGitHubCommit(ctx, repoSlug, version, token)
	// Pin every pull to an immutable 40-character commit SHA before reading manifest or bytes.
	if err != nil {
		return packageexec.Download{}, err
	}
	manifestURL := "https://raw.githubusercontent.com/" + repoSlug + "/" + commit + "/hostlier-packages.json"
	rawManifest, err := c.fetchPackageBytes(ctx, manifestURL, "application/json", token, 1<<20, true)
	// Missing or unreadable manifests abort before selecting any artifact.
	if err != nil {
		return packageexec.Download{}, model.Err("PACKAGE_PULL", "Cannot read hostlier-packages.json from controller")
	}
	manifest, err := gitpackages.DecodeManifest(rawManifest)
	// Malformed manifests must fail closed before issuing artifact requests.
	if err != nil {
		return packageexec.Download{}, model.Err("PACKAGE_PULL", err.Error())
	}
	artifact, err := manifest.SelectArtifact(name, target)
	// Missing platform entries fail before downloading any bytes.
	if err != nil {
		return packageexec.Download{}, model.Err("PACKAGE_PLATFORM", err.Error())
	}
	return c.fetchVerifiedArtifact(ctx, repoURL, repoSlug, commit, name, artifact, token, target)
}

// resolveGitHubCommit returns an immutable 40-character commit SHA for a ref or HEAD.
func (c *Controller) resolveGitHubCommit(ctx context.Context, repoSlug, version, token string) (string, error) {
	ref := version
	// Omitting version follows the repository's default HEAD.
	if ref == "" {
		ref = "HEAD"
	}
	// Already-pinned 40-character SHAs avoid an extra GitHub Commits API request.
	if commitSHAPattern.MatchString(ref) {
		return ref, nil
	}
	client := githubpackages.New(token)
	client.HTTP = c.packageHTTPClient()
	commit, err := client.Commit(ctx, repoSlug, ref)
	// Missing refs or inaccessible private repositories return a typed pull error.
	if err != nil {
		return "", model.Err("PACKAGE_PULL", err.Error())
	}
	return commit, nil
}

// fetchVerifiedArtifact downloads one catalog artifact, verifies its SHA-256 digest and native header.
func (c *Controller) fetchVerifiedArtifact(ctx context.Context, repoURL, repoSlug, commit, name string, artifact gitpackages.Artifact, token string, target packageexec.Platform) (packageexec.Download, error) {
	data, err := c.downloadCatalogArtifact(ctx, repoSlug, commit, artifact, token)
	// Incomplete or unreachable downloads cannot be staged.
	if err != nil {
		return packageexec.Download{}, err
	}
	// Verify the downloaded bytes against the pinned catalog SHA-256 digest.
	if len(data) == 0 || packageexec.Digest(data) != artifact.SHA256 {
		return packageexec.Download{}, model.Err("PACKAGE_PULL", "Package artifact checksum mismatch")
	}
	// Independently verify the native executable format matches this controller.
	if err := packageexec.CheckPlatform(data, target); err != nil {
		return packageexec.Download{}, model.Err("PACKAGE_PLATFORM", err.Error())
	}
	request := packageexec.InstallRequest{
		Name:   name,
		Digest: artifact.SHA256,
		Size:   int64(len(data)),
		Source: packageexec.Source{Repository: repoURL, Version: commit, Asset: name + "-" + target.OS + "-" + target.Arch},
	}
	return packageexec.Download{Data: data, Request: request}, nil
}

// downloadCatalogArtifact reads either a tracked GitHub raw blob or an HTTPS artifact URL.
func (c *Controller) downloadCatalogArtifact(ctx context.Context, repoSlug, commit string, artifact gitpackages.Artifact, token string) ([]byte, error) {
	// Tracked Git blobs are fetched directly from raw.githubusercontent.com at the pinned commit.
	if artifact.Path != "" {
		rawURL := "https://raw.githubusercontent.com/" + repoSlug + "/" + commit + "/" + artifact.Path
		return c.fetchPackageBytes(ctx, rawURL, "application/octet-stream", token, packageexec.MaxBinaryBytes, true)
	}
	source := canonicalizeOfficialAssetURL(repoSlug, artifact.URL)
	// Scoped bearer tokens apply only to matching GitHub release-asset endpoints for this repository.
	sendToken := matchesGitHubAssetEndpoint(repoSlug, source)
	return c.fetchPackageBytes(ctx, source, "application/octet-stream", token, packageexec.MaxBinaryBytes, sendToken)
}

// fetchPackageBytes downloads one bounded HTTPS response with optional scoped bearer auth and 401 public fallback.
func (c *Controller) fetchPackageBytes(ctx context.Context, source, accept, token string, limit int64, sendToken bool) ([]byte, error) {
	httpClient := c.packageHTTPClient()
	useAuth := sendToken && token != ""
	response, err := doPackageGET(ctx, httpClient, source, accept, token, useAuth)
	// Hide raw transport diagnostics that could contain signed redirect URLs.
	if err != nil {
		return nil, model.Err("PACKAGE_PULL", "Controller package download failed")
	}
	// Retry public endpoints anonymously if a supplied token returns HTTP 401.
	if useAuth && response.StatusCode == http.StatusUnauthorized {
		response = retryPackageGETAnonymous(ctx, httpClient, source, accept, response)
	}
	defer response.Body.Close()
	// Report only the HTTP status code without leaking upstream error bodies.
	if response.StatusCode != http.StatusOK {
		return nil, model.Err("PACKAGE_PULL", fmt.Sprintf("Package artifact returned HTTP %d", response.StatusCode))
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	// Reject truncated or oversized payloads before checksum verification.
	if err != nil || int64(len(data)) > limit {
		return nil, model.Err("PACKAGE_PULL", "Package artifact incomplete or too large")
	}
	return data, nil
}

// doPackageGET issues one bounded HTTPS GET request with optional bearer authentication.
func doPackageGET(ctx context.Context, httpClient *http.Client, source, accept, token string, useAuth bool) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	// Reject malformed URLs before dialing any remote host.
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", accept)
	// Attach bearer credentials only when explicitly authorized for this endpoint.
	if useAuth && token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	return httpClient.Do(request)
}

// retryPackageGETAnonymous retries a 401 response without Authorization, keeping 401 for private repos.
func retryPackageGETAnonymous(ctx context.Context, httpClient *http.Client, source, accept string, original *http.Response) *http.Response {
	retry, err := doPackageGET(ctx, httpClient, source, accept, "", false)
	// Adopt the anonymous response only when it succeeds cleanly.
	if err == nil && retry.StatusCode == http.StatusOK {
		original.Body.Close()
		return retry
	}
	// Close any unsuccessful retry body and preserve the original 401 diagnostic.
	if retry != nil && retry.Body != nil {
		retry.Body.Close()
	}
	return original
}

// packageHTTPClient returns an SSRF-guarded HTTPS client (or the test-injected client with safe redirects).
func (c *Controller) packageHTTPClient() *http.Client {
	// Tests may inject an isolated HTTP transport while preserving redirect safety.
	if c.opts.PackageHTTPClient != nil {
		cloned := *c.opts.PackageHTTPClient
		cloned.CheckRedirect = safePackageRedirect
		return &cloned
	}
	return &http.Client{
		Timeout:       5 * time.Minute,
		Transport:     &http.Transport{DialContext: safePackageHTTPDial},
		CheckRedirect: safePackageRedirect,
	}
}

// safePackageHTTPDial resolves target addresses and rejects loopback, private, link-local, or metadata IPs.
func safePackageHTTPDial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	// Require an explicit host and port before DNS resolution.
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	// Abort if DNS lookup fails or yields no addresses.
	if err != nil || len(ips) == 0 {
		return nil, errors.New("cannot resolve package host")
	}
	// Every resolved address must be publicly routable to block SSRF and DNS rebinding.
	for _, ip := range ips {
		// Reject loopback, RFC1918, link-local, and cloud metadata destinations.
		if !publicRoutableIP(ip) {
			return nil, errors.New("package download target resolved to a non-public IP address")
		}
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
}

// safePackageRedirect enforces HTTPS redirects without embedded credentials and strips Authorization headers.
func safePackageRedirect(request *http.Request, previous []*http.Request) error {
	// Never downgrade to HTTP, embed credentials, or follow unbounded redirect loops.
	if request.URL.Scheme != "https" || request.URL.User != nil || len(previous) >= 5 {
		return errors.New("unsafe package download redirect")
	}
	request.Header.Del("Authorization")
	return nil
}

// githubHTTPSRepository extracts OWNER/REPO from an HTTPS GitHub URL, returning empty for other hosts.
func githubHTTPSRepository(source string) string {
	parsed, err := url.Parse(source)
	// Only plain HTTPS github.com URLs qualify for controller GitHub API pull.
	if err != nil || parsed.Scheme != "https" || parsed.Host != "github.com" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return ""
	}
	slug := strings.TrimSuffix(strings.TrimPrefix(parsed.Path, "/"), ".git")
	// Validate literal owner/repo coordinates before constructing API routes.
	if githubpackages.ValidateSelection(slug, "HEAD") != nil {
		return ""
	}
	return slug
}

// canonicalizeOfficialAssetURL rewrites legacy Usefused/hostlier-packages asset URLs to Hostlier/hostlier-packages.
func canonicalizeOfficialAssetURL(repoSlug, rawURL string) string {
	// Custom repositories never trigger official repository path rewriting.
	if !strings.EqualFold(repoSlug, githubpackages.DefaultRepository) && !strings.EqualFold(repoSlug, githubpackages.LegacyRepository) {
		return rawURL
	}
	parsed, err := url.Parse(rawURL)
	prefix := "/repos/" + githubpackages.LegacyRepository + "/releases/assets/"
	// Rewrite only exact legacy GitHub release asset API URLs.
	if err == nil && parsed.Scheme == "https" && parsed.Host == "api.github.com" && strings.HasPrefix(parsed.Path, prefix) {
		parsed.Path = "/repos/" + githubpackages.DefaultRepository + "/releases/assets/" + strings.TrimPrefix(parsed.Path, prefix)
		return parsed.String()
	}
	return rawURL
}

// matchesGitHubAssetEndpoint checks whether rawURL is an exact release-asset API URL for repoSlug.
func matchesGitHubAssetEndpoint(repoSlug, rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	// Only trusted api.github.com HTTPS paths without queries may receive bearer tokens.
	if err != nil || parsed.Scheme != "https" || parsed.Host != "api.github.com" || parsed.RawQuery != "" {
		return false
	}
	repo := repoSlug
	// Normalize pre-transfer official repository names to their canonical owner.
	if strings.EqualFold(repo, githubpackages.LegacyRepository) {
		repo = githubpackages.DefaultRepository
	}
	prefix := "/repos/" + repo + "/releases/assets/"
	// Restrict token use to release-asset endpoints for that same repository.
	if !strings.HasPrefix(parsed.Path, prefix) {
		return false
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(parsed.Path, prefix), 10, 64)
	return err == nil && id > 0
}

// packagePullError converts controller pull timeouts into typed PACKAGE_PULL errors for CLI fallback.
func packagePullError(attempt, request context.Context, err error) error {
	// Surface controller-side timeouts distinctly when the CLI connection is still alive.
	if errors.Is(err, context.DeadlineExceeded) && attempt.Err() == context.DeadlineExceeded && request.Err() == nil {
		return model.Err("PACKAGE_PULL", "Controller package download timed out")
	}
	return err
}
