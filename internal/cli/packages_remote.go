package cli

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"hostlier/internal/githubpackages"
	"hostlier/internal/model"
	"hostlier/internal/packageexec"
)

// remotePackages manages the explicitly selected controller through its existing authenticated transport.
func (s *session) remotePackages() error {
	// Validate target and source intent before opening the remote connection.
	if err := s.validateRemotePackages(); err != nil {
		return err
	}
	// Profile or TLS failures must never fall back to a local installation.
	if err := s.connectRemote(); err != nil {
		return err
	}
	// Remote inventory does not execute or install anything.
	if s.sub == "list" && len(s.parsed.args) == 2 {
		return s.getPrint("/v1/packages")
	}
	// Explicit discovery selects one installed remote package.
	if s.sub == "describe" && len(s.parsed.args) == 3 {
		return s.getPrint("/v1/packages/" + url.PathEscape(s.target) + "/describe")
	}
	// Only the validated installation operation may upload bytes.
	if s.sub != "install" {
		return model.Err("ARGUMENTS", packageUsage)
	}
	return s.installRemotePackage()
}

// installRemotePackage prefers controller-side download for remote catalogs, falling back to verified chunked upload when needed.
func (s *session) installRemotePackage() error {
	targetLabel := s.remotePackageLabel()
	// Ask the controller to download public or controller-authenticated catalogs directly before using laptop bandwidth.
	if s.shouldTryControllerPull() {
		request, fallback, err := s.tryControllerPackagePull(targetLabel)
		// Fatal authorization, secret, or explicit --auth-secret failures stop without consulting laptop credentials.
		if err != nil {
			return err
		}
		// Controller-staged bytes skip chunked upload and proceed straight to exact human approval.
		if !fallback {
			return s.activateRemotePackage(request, targetLabel)
		}
	}
	return s.uploadAndActivatePackage(targetLabel)
}

// shouldTryControllerPull enables controller-side pull for catalog installs unless --file, --upload, or a local/SSH URL was chosen.
func (s *session) shouldTryControllerPull() bool {
	// Local files and explicit --upload always transfer from the CLI machine.
	if s.flags["file"] != "" || s.flags["upload"] != "" {
		return false
	}
	// GitHub release mode and explicit controller auth secrets always route to controller pull first.
	if s.flags["github"] != "" || s.flags["auth-secret"] != "" {
		return true
	}
	return strings.HasPrefix(s.packageRepository(), "https://")
}

// tryControllerPackagePull asks the controller to fetch and stage inert package bytes before approval.
func (s *session) tryControllerPackagePull(targetLabel string) (packageexec.InstallRequest, bool, error) {
	s.packageProgress("Asking %s to download %s from %s...", targetLabel, s.target, s.packageSourceLabel())
	body := packageexec.PullRequest{
		Name:       s.target,
		Repository: s.flags["repository"],
		GitHub:     s.flags["github"],
		Version:    s.flags["version"],
		AuthSecret: strings.TrimPrefix(strings.TrimSpace(s.flags["auth-secret"]), "secret://"),
	}
	var staged packageexec.InstallRequest
	err := s.request("POST", "/v1/packages/pull", body, &staged)
	// A successful controller pull returns the exact pinned metadata ready for approval.
	if err == nil {
		// Validate the returned digest and size before requesting human approval.
		if err = staged.Validate(); err != nil {
			return staged, false, model.Err("PACKAGE_IDENTITY", "Controller returned an invalid staged package identity")
		}
		return staged, false, nil
	}
	// Never silently fall back to laptop credentials when the user explicitly supplied --auth-secret.
	if s.flags["auth-secret"] != "" || !packagePullFallbackError(err) {
		return packageexec.InstallRequest{}, false, err
	}
	s.packageProgress("%s could not download %s directly; downloading locally and uploading...", targetLabel, s.target)
	return packageexec.InstallRequest{}, true, nil
}

// packagePullFallbackError identifies older controllers or remote-source errors that safely permit CLI fallback upload.
func packagePullFallbackError(err error) bool {
	var failure *model.Error
	// Only typed fallback codes switch to local download + upload.
	if !errors.As(err, &failure) {
		return false
	}
	return failure.Code == "NOT_FOUND" || failure.Code == "PACKAGE_PULL_UNSUPPORTED" || failure.Code == "PACKAGE_PULL"
}

// uploadAndActivatePackage downloads or reads locally, uploads in negotiated chunks, then activates on the controller.
func (s *session) uploadAndActivatePackage(targetLabel string) error {
	s.packageProgress("Checking platform on %s...", targetLabel)
	var target packageexec.PlatformInfo
	// Server architecture, not laptop architecture, selects the release artifact.
	if err := s.request("GET", "/v1/packages/platform", nil, &target); err != nil {
		return err
	}
	download, err := s.remotePackageSource(target.Platform)
	// Source validation happens before any server-side upload.
	if err != nil {
		return err
	}
	// Uploading inert bytes is distinct from granting executable installation authority.
	if err = s.uploadPackage(download, packageUploadChunkSize(target)); err != nil {
		return err
	}
	return s.activateRemotePackage(download.Request, targetLabel)
}

// activateRemotePackage submits staged package metadata for human approval and verifies the installed receipt.
func (s *session) activateRemotePackage(request packageexec.InstallRequest, targetLabel string) error {
	s.packageProgress("Activating %s on %s...", s.target, targetLabel)
	var installed packageexec.Installation
	// Existing approval handling binds the owner decision to this name, digest and source metadata.
	if err := s.request("POST", "/v1/packages", request, &installed); err != nil {
		return err
	}
	// A remote success must identify the exact bytes the CLI requested.
	if installed.Name != request.Name || installed.Digest != request.Digest {
		return model.Err("PACKAGE_IDENTITY", "Controller returned a different installed package identity")
	}
	return s.print(installed)
}

// packageUploadChunkSize selects the largest chunk size advertised by the controller, defaulting to 64 KiB for legacy controllers.
func packageUploadChunkSize(target packageexec.PlatformInfo) int {
	// Older controllers omit MaxChunkBytes and accept up to 64 KiB chunks.
	if target.MaxChunkBytes <= 0 {
		return packageexec.LegacyChunkBytes
	}
	return min(target.MaxChunkBytes, packageexec.ChunkBytes)
}

// remotePackageSource never sends GitHub credentials or laptop filesystem paths to the controller.
func (s *session) remotePackageSource(target packageexec.Platform) (githubpackages.Download, error) {
	// Release lookup and download stay on the authenticated CLI machine.
	if s.flags["file"] == "" {
		s.packageProgress("Downloading %s (%s/%s) from %s...", s.target, target.OS, target.Arch, s.packageSourceLabel())
		return s.packageDownload(target)
	}
	s.packageProgress("Reading %s binary for %s/%s...", s.target, target.OS, target.Arch)
	data, err := packageexec.ReadSource(s.packageFile())
	// Unsafe local inputs cannot be converted into privileged remote uploads.
	if err != nil {
		return githubpackages.Download{}, err
	}
	// User-supplied files must also match the actual server architecture.
	if err = packageexec.CheckPlatform(data, target); err != nil {
		return githubpackages.Download{}, err
	}
	request := packageexec.InstallRequest{Name: s.target, Digest: packageexec.Digest(data), Size: int64(len(data))}
	return githubpackages.Download{Request: request, Data: data}, nil
}

// uploadPackage transfers bounded replayable chunks without executing or activating their content.
func (s *session) uploadPackage(download githubpackages.Download, chunkSize int) error {
	progress := s.newUploadProgress(download.Request.Name, download.Request.Size)
	progress.start()
	sent := int64(0)
	// Terminate any partial inline TTY progress line before returning an error.
	defer func() { progress.finish(sent) }()
	// Every chunk has a deterministic identity for connection-loss retries.
	for offset := 0; offset < len(download.Data); offset += chunkSize {
		end := min(offset+chunkSize, len(download.Data))
		body := map[string]any{"offset": offset, "data": download.Data[offset:end], "requestId": fmt.Sprintf("%s-%d", download.Request.Digest, offset)}
		var response struct {
			Offset int64 `json:"offset"`
		}
		// Exact chunk replays are checked by the server against the retained prefix.
		if err := s.request("POST", "/v1/package-uploads/"+download.Request.Digest+"/chunks", body, &response); err != nil {
			return err
		}
		// Reject incomplete or impossible acknowledgements before requesting activation.
		if response.Offset < int64(end) || response.Offset > download.Request.Size {
			return model.Err("PACKAGE_UPLOAD", "Controller did not retain the expected package bytes")
		}
		sent = int64(end)
		progress.update(sent)
	}
	return nil
}

// validateRemotePackages rejects conflicting targets and invalid installation intent.
func (s *session) validateRemotePackages() error {
	// Local state paths and --local must not silently redirect a remote package request.
	if s.flags["state-dir"] != "" || s.flags["local"] != "" || (s.flags["server"] != "" && s.flags["socket"] != "") {
		return model.Err("ARGUMENTS", "Select one remote --server or --socket; --local and --state-dir are for local installation only")
	}
	// Invalid installation options are rejected before opening a connection.
	if s.sub == "install" {
		// Installation source validation precedes network access.
		if err := s.validatePackageInstall(); err != nil {
			return err
		}
	}
	return nil
}
