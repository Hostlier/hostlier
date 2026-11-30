package cli

import (
	"errors"
	"go/version"
	"os"
	"path/filepath"

	"golang.org/x/mod/modfile"
	"hostlier/internal/model"
)

// installWorkflowGoSDK installs the common Go authoring and invocation package.
func (s *session) installWorkflowGoSDK() error {
	// Installation is local source preparation, never controller deployment.
	if len(s.parsed.args) != 3 {
		return model.Err("ARGUMENTS", "Usage: sdk install go --directory GO_PROJECT")
	}
	root, err := filepath.Abs(defaultValue(s.flags["directory"], s.cwd))
	// Resolve the destination without changing the process working directory.
	if err != nil {
		return err
	}
	module, err := workflowModule(root)
	// Validate the module and language level before writing generated sources.
	if err != nil {
		return err
	}
	destination := filepath.Join(root, "hostlierworkflow")
	// Protect user-owned packages before staging generated sources.
	if err := workflowSDKDestination(destination); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(root, ".hostlierworkflow-")
	// Stage inside the project filesystem so publication can use atomic rename.
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	// Do not publish a partially copied SDK source tree.
	if err := copyWorkflowSDK(stage, module); err != nil {
		return err
	}
	// Add native controller transport requirements using the existing offline SDK installer.
	if err := s.workflowSDKRequirements(root); err != nil {
		return err
	}
	// Preserve installation failure instead of reporting the destination as ready.
	if err := replaceWorkflowSDK(stage, destination); err != nil {
		return err
	}
	return s.print(map[string]string{"directory": destination, "import": module + "/hostlierworkflow"})
}

// workflowModule requires the standard library version used by the standalone SDK.
func workflowModule(root string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(root, "go.mod"))
	// A source installer must not create or replace the project's module definition.
	if err != nil || len(raw) > 1<<20 {
		return "", model.Err("SDK_DIRECTORY", "Choose an existing Go module")
	}
	module, err := modfile.ParseLax("go.mod", raw, nil)
	// Missing language declarations would compile generics under an older default.
	if err != nil || module.Module == nil || module.Go == nil {
		return "", model.Err("SDK_DIRECTORY", "Workflow SDK requires a Go module declaring go 1.24.0 or newer")
	}
	// Native gRPC transport follows the same Go baseline as the controller client SDK.
	if version.Compare("go"+module.Go.Version, "go1.24.0") < 0 {
		return "", model.Err("SDK_DIRECTORY", "Workflow SDK requires Go 1.24.0 or newer")
	}
	return module.Module.Mod.Path, nil
}

// workflowSDKDestination protects existing user packages and redirected installation paths.
func workflowSDKDestination(path string) error {
	info, err := os.Lstat(path)
	// An absent destination is available for a first SDK installation.
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	// Unreadable paths cannot establish SDK ownership.
	if err != nil {
		return err
	}
	// Files and symlinks cannot be adopted as generated package directories.
	if !info.IsDir() {
		return model.Err("SDK_CONFLICT", "Workflow SDK destination is not a directory")
	}
	marker, err := os.ReadFile(filepath.Join(path, ".hostlier-workflow-sdk"))
	// Only the explicit installer marker authorizes replacing an existing package.
	if err != nil || string(marker) != "bundled\n" {
		return model.Err("SDK_CONFLICT", "Existing hostlierworkflow package is not owned by Hostlier")
	}
	return nil
}

// replaceWorkflowSDK publishes a complete source tree and restores the previous one on failure.
func replaceWorkflowSDK(stage, destination string) error {
	_, err := os.Lstat(destination)
	// First installation needs no previous package backup.
	if errors.Is(err, os.ErrNotExist) {
		return os.Rename(stage, destination)
	}
	// An inaccessible destination must not be overwritten speculatively.
	if err != nil {
		return err
	}
	backup := stage + ".old"
	// Retain the old complete source tree until its replacement is published.
	if err := os.Rename(destination, backup); err != nil {
		return err
	}
	// Restore the previous package if atomic publication fails.
	if err := os.Rename(stage, destination); err != nil {
		_ = os.Rename(backup, destination)
		return err
	}
	return os.RemoveAll(backup)
}
