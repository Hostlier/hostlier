package cli

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"hostlier/internal/githubpackages"
	"hostlier/internal/gitpackages"
	"hostlier/internal/model"
	"hostlier/internal/packageexec"
)

const officialPackageCatalog = "https://github.com/" + githubpackages.DefaultRepository + ".git"

// packageRepository selects the official Git catalog unless the caller explicitly requests GitHub releases.
func (s *session) packageRepository() string {
	// An explicit release transport is independent of Git catalogs.
	if s.flags["github"] != "" {
		return ""
	}
	return defaultValue(s.flags["repository"], officialPackageCatalog)
}

// validatePackageRepository validates the selected transport without discovering credentials.
func (s *session) validatePackageRepository() error {
	// A request cannot claim both a provider release and a different Git source.
	if s.flags["repository"] != "" && s.flags["github"] != "" {
		return model.Err("ARGUMENTS", "Select either --repository GIT_URL or --github OWNER/REPO")
	}
	version := s.flags["version"]
	// Generic Git catalogs default to HEAD without assuming release APIs exist.
	if repository := s.packageRepository(); repository != "" {
		return gitpackages.ValidateSelection(repository, version)
	}
	return githubpackages.ValidateSelection(s.flags["github"], defaultValue(version, "latest"))
}

// packageCatalog dispatches discovery by source transport while sharing one catalog format.
func (s *session) packageCatalog() (packageexec.Catalog, error) {
	// Git URLs work independently of GitHub release conventions.
	if repository := s.packageRepository(); repository != "" {
		return s.gitClient().Available(s.ctx, repository, s.flags["version"])
	}
	return s.githubClient(s.flags["github"]).Available(s.ctx, s.flags["github"], s.flags["version"])
}

// isOfficialPackageRepository identifies the public official Hostlier package catalog and its pre-transfer name.
func isOfficialPackageRepository(repository string) bool {
	return strings.EqualFold(repository, githubpackages.DefaultRepository) || strings.EqualFold(repository, githubpackages.LegacyRepository)
}

// gitClient uses normal local Git credentials, with existing GitHub login convenience only for custom GitHub sources.
func (s *session) gitClient() *gitpackages.Client {
	// Tests can select isolated artifact transport while exercising real local Git repositories.
	if s.options.Git != nil {
		return s.options.Git
	}
	client := gitpackages.New()
	repository := githubGitRepository(s.packageRepository())
	// Other Git providers use the caller's own credential helper or SSH configuration.
	if repository == "" {
		return client
	}
	token := ""
	// The official Hostlier/hostlier-packages catalog is public and never needs local GitHub CLI credentials.
	if !isOfficialPackageRepository(repository) {
		token = githubpackages.Credentials(s.ctx)
	}
	// Git itself uses its configured credential helper. API credentials apply only to matching custom release-asset URLs.
	client.HTTP.Transport = repositoryArtifactTransport{repository: repository, token: token, base: http.DefaultTransport}
	return client
}

// githubGitRepository recognizes only genuine GitHub source URLs for optional existing-login support.
func githubGitRepository(source string) string {
	repository := ""
	// Git's standard SSH shorthand has a fixed host boundary.
	if strings.HasPrefix(source, "git@github.com:") {
		repository = strings.TrimPrefix(source, "git@github.com:")
	} else {
		parsed, err := url.Parse(source)
		// Arbitrary host suffixes must never receive GitHub credentials.
		if err != nil || parsed.Host != "github.com" {
			return ""
		}
		repository = strings.TrimPrefix(parsed.Path, "/")
	}
	repository = strings.TrimSuffix(repository, ".git")
	// Public repository coordinates must still satisfy the provider's literal owner/name grammar.
	if githubpackages.ValidateSelection(repository, "HEAD") != nil {
		return ""
	}
	return repository
}

// repositoryArtifactTransport authenticates only GitHub asset API requests belonging to the selected Git source.
type repositoryArtifactTransport struct {
	repository, token string
	base              http.RoundTripper
}

// RoundTrip keeps private GitHub release support optional without leaking its token to generic artifact hosts.
func (t repositoryArtifactTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	attempt := t.prepareRequest(request, true)
	authenticated := attempt.Header.Get("Authorization") != ""
	response, err := t.base.RoundTrip(attempt)
	// A stale or expired local GitHub token should not break public release asset downloads.
	if err != nil || !authenticated || response.StatusCode != http.StatusUnauthorized {
		return response, err
	}
	return t.retryAnonymous(request, response)
}

// prepareRequest clones and canonicalizes the request, attaching credentials only for matching asset endpoints.
func (t repositoryArtifactTransport) prepareRequest(request *http.Request, authenticate bool) *http.Request {
	cloned := request.Clone(request.Context())
	t.canonicalizeAssetURL(cloned)
	// Repository credentials apply only to exact asset endpoints for that same source repository.
	if authenticate && t.matches(cloned) && t.token != "" {
		cloned.Header.Set("Authorization", "Bearer "+t.token)
	} else {
		cloned.Header.Del("Authorization")
	}
	return cloned
}

// retryAnonymous retries a 401 asset lookup without credentials so public catalogs survive expired local tokens.
func (t repositoryArtifactTransport) retryAnonymous(request *http.Request, original *http.Response) (*http.Response, error) {
	retry, err := t.base.RoundTrip(t.prepareRequest(request, false))
	// Use the anonymous response whenever it succeeds or redirects to the asset download; preserve 401 for private repos.
	if err == nil && retry.StatusCode < http.StatusBadRequest {
		original.Body.Close()
		return retry, nil
	}
	// Close any unsuccessful retry body before returning the original 401 diagnostic.
	if retry != nil && retry.Body != nil {
		retry.Body.Close()
	}
	return original, nil
}

// matches rejects cross-origin redirects, arbitrary API routes and other repositories' asset identities.
func (t repositoryArtifactTransport) matches(request *http.Request) bool {
	// Only the trusted HTTPS API origin can receive this host's token.
	if request.URL.Scheme != "https" || request.URL.Host != "api.github.com" || request.URL.RawQuery != "" {
		return false
	}
	repository := t.repository
	// Old catalog selections still refer to the same transferred official repository.
	if repository == githubpackages.LegacyRepository {
		repository = githubpackages.DefaultRepository
	}
	prefix := "/repos/" + repository + "/releases/assets/"
	// A manifest may not repurpose package access to another API surface.
	if !strings.HasPrefix(request.URL.Path, prefix) {
		return false
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(request.URL.Path, prefix), 10, 64)
	return err == nil && id > 0
}

// canonicalizeAssetURL avoids a credential-dropping redirect for pinned pre-transfer catalogs.
func (t repositoryArtifactTransport) canonicalizeAssetURL(request *http.Request) {
	// Custom repositories never gain access to either official repository's credentials.
	if t.repository != githubpackages.DefaultRepository && t.repository != githubpackages.LegacyRepository {
		return
	}
	prefix := "/repos/" + githubpackages.LegacyRepository + "/releases/assets/"
	// Rewrite only known GitHub asset routes; all other URL validation remains in matches.
	if request.URL.Scheme == "https" && request.URL.Host == "api.github.com" && strings.HasPrefix(request.URL.Path, prefix) {
		target := *request.URL
		target.Path = "/repos/" + githubpackages.DefaultRepository + "/releases/assets/" + strings.TrimPrefix(target.Path, prefix)
		request.URL = &target
	}
}
