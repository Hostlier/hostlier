package cli

import (
	"path/filepath"
	"runtime"

	"hostlier/internal/githubpackages"
	"hostlier/internal/model"
	"hostlier/internal/packageexec"
)

const packageUsage = "Usage: hostlier package add NAME; package install NAME [--file BINARY | [--repository GIT_URL | --github OWNER/REPO] [--version TAG_OR_COMMIT] [--auth-secret SECRET | --upload]] [--server NAME | --local | --state-dir DIR]; package list [--server NAME | --local | --state-dir DIR]; package describe NAME [--server NAME | --local | --state-dir DIR]; package available [--repository GIT_URL | --github OWNER/REPO] [--version TAG] [--server NAME]"

// packages selects remote controller management (explicit or via default connected profile) or local administration.
func (s *session) packages() error {
	// Enrollment edits project metadata before any package inventory or remote selection.
	if s.sub == "add" {
		return s.addProjectPackage()
	}
	// Fleet installation requires a connection to the target controller rather than ambiguous implicit routing.
	if s.flags["on"] != "" {
		return model.Err("ARGUMENTS", "Connect directly to the package host with --server NAME")
	}
	// Repository discovery is distinct from installed-package inventory.
	if s.availablePackageCommand() {
		return s.availablePackages()
	}
	// Validate command shape and source options before reading profiles or opening connections.
	if err := s.validatePackageSubcommand(); err != nil {
		return err
	}
	remote, err := s.useRemotePackageTarget()
	// Abort before mutating state when target selection is conflicting or unreadable.
	if err != nil {
		return err
	}
	// Explicit remote targets and connected default profiles never silently write to this machine's local package directory.
	if remote {
		return s.remotePackages()
	}
	return s.localPackages()
}

// validatePackageSubcommand rejects unknown subcommands and malformed arguments before profile or network lookup.
func (s *session) validatePackageSubcommand() error {
	// Dispatch validation only for supported inventory, description, and installation actions.
	switch s.sub {
	// Package list accepts no positional package name.
	case "list":
		// Reject trailing positionals before contacting a controller.
		if len(s.parsed.args) != 2 {
			return model.Err("ARGUMENTS", packageUsage)
		}
		return nil
	// Package describe requires one valid installed package name.
	case "describe":
		// Reject missing or malformed names before executing or querying a package.
		if len(s.parsed.args) != 3 || !packageexec.ValidName(s.target) {
			return model.Err("ARGUMENTS", packageUsage)
		}
		return nil
	// Package install enforces source and approval rules before profile or network lookup.
	case "install":
		return s.validatePackageInstall()
	// Any other subcommand fails with the supported usage summary.
	default:
		return model.Err("ARGUMENTS", packageUsage)
	}
}

// useRemotePackageTarget chooses remote management for explicit targets or a connected default server profile, unless --local or --state-dir is set.
func (s *session) useRemotePackageTarget() (bool, error) {
	explicitRemote := s.flags["server"] != "" || s.flags["socket"] != ""
	explicitLocal := s.flags["local"] != "" || s.flags["state-dir"] != ""
	// Local filesystem administration and remote controller targets are mutually exclusive.
	if explicitRemote && explicitLocal {
		return false, model.Err("ARGUMENTS", "Select either --server/--socket or --local/--state-dir")
	}
	// Explicit server or socket selections always route to remote management.
	if explicitRemote {
		return true, nil
	}
	// Explicit local overrides never consult saved remote profiles.
	if explicitLocal {
		return false, nil
	}
	return s.defaultProfilePackageTarget()
}

// defaultProfilePackageTarget binds unqualified package commands to profiles.Current when a direct controller profile is selected.
func (s *session) defaultProfilePackageTarget() (bool, error) {
	profiles, err := s.store.List()
	// Unreadable profile stores must fail rather than silently falling back to local storage.
	if err != nil {
		return false, err
	}
	// Unconnected workstations continue using local filesystem package management.
	if profiles.Current == "" {
		return false, nil
	}
	// Enrolled worker selections cannot proxy package administration; require a direct controller target or --local.
	if profiles.CurrentHost != "" && profiles.CurrentHost != "local" {
		return false, model.Err("ARGUMENTS", "Current target is enrolled host "+profiles.Current+"/"+profiles.CurrentHost+"; connect directly to the package host with --server NAME, or pass --local")
	}
	s.flags["server"] = profiles.Current
	return true, nil
}

// localPackages preserves offline installation and inventory for administrator-owned files.
func (s *session) localPackages() error {
	runner := s.localInstallation()
	// Inventory measures local artifacts without contacting a controller.
	if s.sub == "list" && len(s.parsed.args) == 2 {
		items, err := runner.Installed()
		// Failed local package operations must not print success.
		if err != nil {
			return err
		}
		return s.print(items)
	}
	// Explicit local discovery executes only a previously installed package.
	if s.sub == "describe" && len(s.parsed.args) == 3 {
		selected, err := s.localPackageRunner(s.target)
		// Missing or unsafe local binaries must abort before executing describe.
		if err != nil {
			return err
		}
		capability, err := selected.Describe(s.ctx, s.target)
		// Failed local package operations must not print success.
		if err != nil {
			return err
		}
		return s.print(capability)
	}
	return s.installPackage(runner)
}

// validatePackageInstall validates package identity, rejects broad approval bypasses, and separates file and catalog sources.
func (s *session) validatePackageInstall() error {
	// Remote executable authority must remain bound to one package identity.
	if s.sub != "install" || len(s.parsed.args) != 3 || !packageexec.ValidName(s.target) {
		return model.Err("ARGUMENTS", packageUsage)
	}
	// --yes is reserved for server initialization, including when installing packages remotely.
	if s.flags["yes"] != "" {
		return model.Err("APPROVAL_REQUIRED", "--yes is not supported for package installation")
	}
	// Controller-pull auth and explicit CLI upload mode are mutually exclusive.
	if s.flags["auth-secret"] != "" && s.flags["upload"] != "" {
		return model.Err("ARGUMENTS", "Select either --auth-secret SECRET or --upload")
	}
	return s.validatePackageInstallSource()
}

// validatePackageInstallSource prevents mixing local binary files with catalog or controller-pull flags.
func (s *session) validatePackageInstallSource() error {
	fromFile := s.flags["file"] != ""
	fromCatalog := s.flags["github"] != "" || s.flags["repository"] != "" || s.flags["version"] != "" || s.flags["auth-secret"] != "" || s.flags["upload"] != ""
	// A caller cannot mix local binary content with catalog source, version, or pull options.
	if fromFile && fromCatalog {
		return model.Err("ARGUMENTS", packageUsage)
	}
	// Local binary installation bypasses catalog transport checks.
	if fromFile {
		return nil
	}
	// Omitting --file defaults to the official Git catalog at HEAD (or --github at latest) and pins the resolved revision.
	return s.validatePackageRepository()
}

// installPackage preserves offline file installation and adds verified GitHub release artifacts.
func (s *session) installPackage(runner packageexec.Runner) error {
	// Remote transfer flags have no meaning when installing onto the local filesystem.
	if s.flags["auth-secret"] != "" || s.flags["upload"] != "" {
		return model.Err("ARGUMENTS", "--auth-secret and --upload require a remote server")
	}
	// Validate before accessing either local files or GitHub.
	if err := s.validatePackageInstall(); err != nil {
		return err
	}
	// Explicit local binary installation keeps its existing administrator-owned file checks.
	if s.flags["file"] != "" {
		s.packageProgress("Installing %s locally...", s.target)
		item, err := runner.Install(s.target, s.packageFile())
		// Failed local package operations must not print success.
		if err != nil {
			return err
		}
		return s.print(item)
	}
	target := packageexec.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH}
	s.packageProgress("Downloading %s (%s/%s) from %s...", s.target, target.OS, target.Arch, s.packageSourceLabel())
	download, err := s.packageDownload(target)
	// Only a complete checksum-verified native artifact can be activated locally.
	if err != nil {
		return err
	}
	s.packageProgress("Installing %s locally...", s.target)
	item, err := runner.InstallVerified(download.Request, download.Data)
	// Failed local installation must not print success.
	if err != nil {
		return err
	}
	return s.print(item)
}

// packageFile resolves an explicitly selected binary relative to this invocation's working directory.
func (s *session) packageFile() string {
	source := s.flags["file"]
	// Absolute source paths retain their administrator-selected identity.
	if !filepath.IsAbs(source) {
		source = filepath.Join(s.cwd, source)
	}
	return source
}

// githubClient keeps repository access on the CLI machine and skips local credentials for the public official catalog.
func (s *session) githubClient(repository string) *githubpackages.Client {
	// Tests may supply an isolated GitHub API fixture.
	if s.options.GitHub != nil {
		return s.options.GitHub
	}
	// The official Hostlier/hostlier-packages repository is public and requires no gh auth token.
	if isOfficialPackageRepository(repository) {
		return githubpackages.New("")
	}
	return githubpackages.New(githubpackages.Credentials(s.ctx))
}

// packageDownload chooses exactly one release artifact for the receiving machine.
func (s *session) packageDownload(target packageexec.Platform) (githubpackages.Download, error) {
	// Generic Git repositories carry a catalog independent of hosting-provider release APIs.
	if repository := s.packageRepository(); repository != "" {
		return s.gitClient().Package(s.ctx, repository, defaultValue(s.flags["version"], "HEAD"), s.target, target)
	}
	repository := s.flags["github"]
	version := s.flags["version"]
	// Invalid coordinates should not trigger local credential discovery.
	if err := githubpackages.ValidateSelection(repository, defaultValue(version, "latest")); err != nil {
		return githubpackages.Download{}, err
	}
	return s.githubClient(repository).Package(s.ctx, repository, version, s.target, target)
}
