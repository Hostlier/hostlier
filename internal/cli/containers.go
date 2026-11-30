package cli

import (
	"fmt"
	"hostlier/internal/artifact"
	"hostlier/internal/config"
	"hostlier/internal/model"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// prepareContainerSource stages registry images and local container inputs as verified immutable content.
func (s *session) prepareContainerSource(p model.Project) (model.Project, error) {
	source, prepare, err := containerPreparationInput(p)
	// Already prepared artifacts and unrelated sources never trigger registry access.
	if err != nil || !prepare {
		return p, err
	}
	receipt, err := s.prepareImageSource(source)
	// Existing authorization, resumability and integrity checks govern container uploads too.
	if err != nil {
		return p, err
	}
	p.Image = receipt.Image
	// Version-one documents keep their top-level shape; source is a version-two field.
	if p.Source != nil {
		p.Source = &model.Source{Image: receipt.Image}
	}
	return p, nil
}

// containerPreparationInput gives every authored registry image the controller-first preparation flow.
func containerPreparationInput(p model.Project) (model.Source, bool, error) {
	// HTTP crons run directly as controller workflows without a container image.
	if p.HTTP != nil {
		return model.Source{}, false, nil
	}
	// Legacy deployments use the same image preparation without adopting version-two source fields.
	if p.Source == nil {
		return registryPreparationInput(p.Image)
	}
	// Workflow-backed standalone crons pin an installed workflow package rather than a container image.
	if p.Source.Workflow != nil {
		if p.Source.Image != "" || p.Image != "" || p.Source.Container != nil {
			return model.Source{}, false, model.Err("INVALID_CONFIG", "Select only one workload source")
		}
		return model.Source{}, false, nil
	}
	// Local build and archive declarations remain separate from registry image references.
	if p.Source.Container != nil {
		if p.Source.Image != "" || p.Image != "" { // Mixed declarations cannot select a different image implicitly.
			return model.Source{}, false, model.Err("INVALID_CONFIG", "Select only one workload source")
		}
		return *p.Source, true, nil
	}
	// Normalization may already have copied the authored source into Image; preserve only matching copies.
	if p.Image != "" && p.Image != p.Source.Image {
		return model.Source{}, false, model.Err("INVALID_CONFIG", "Conflicting image and source")
	}
	return registryPreparationInput(p.Source.Image)
}

// registryPreparationInput avoids contacting registries for already verified controller artifacts.
func registryPreparationInput(image string) (model.Source, bool, error) {
	// Package outputs, uploaded archives and retained revisions are already available to the controller.
	if image == "" || artifact.IsImage(image) {
		return model.Source{}, false, nil
	}
	return model.Source{Image: image}, true, nil
}

// prepareImageSource keeps local build/archive configuration separate from registry preparation requests.
func (s *session) prepareImageSource(source model.Source) (artifact.Result, error) {
	// Only explicit local sources require project-relative paths or Docker build tooling.
	if source.Container != nil {
		return s.prepareContainer(s.containerPaths(*source.Container))
	}
	return s.prepareRegistryImage(source.Image)
}

// prepareContainer keeps the private build workspace alive until upload or failure completes.
func (s *session) prepareContainer(a model.ContainerSource) (artifact.Result, error) {
	// All local path and platform checks precede local code execution.
	if err := validateContainerInput(a); err != nil {
		return artifact.Result{}, err
	}
	var err error
	a.Architecture, err = s.resolveContainerArchitecture(a.Architecture)
	// Receiver discovery and explicit constraints precede builds, credentials and downloads.
	if err != nil {
		return artifact.Result{}, err
	}
	dir, err := os.MkdirTemp("", "hostlier-container-")
	// A private temporary workspace prevents collisions with other CLI invocations.
	if err != nil {
		return artifact.Result{}, err
	}
	defer os.RemoveAll(dir)
	path, err := s.prepareContainerArchive(dir, a)
	// Failed builds or downloads cannot enter archive verification or artifact upload.
	if err != nil {
		return artifact.Result{}, err
	}
	return s.uploadContainerArchive(dir, path, a.Architecture)
}

// uploadContainerArchive verifies either local or downloaded bytes before transferring immutable content.
func (s *session) uploadContainerArchive(dir, path, architecture string) (artifact.Result, error) {
	fmt.Fprintln(s.errOut, "Preparing verified container image for upload")
	receipt, err := artifact.PrepareContainer(dir, path, architecture)
	// Only verified Linux image content may cross the controller boundary.
	if err != nil {
		return artifact.Result{}, err
	}
	return s.transferArtifact(receipt)
}

// prepareContainerArchive builds an explicitly selected local context or selects a prebuilt archive.
func (s *session) prepareContainerArchive(dir string, a model.ContainerSource) (string, error) {
	// A context explicitly authorizes a local Docker build; archives never execute application code.
	if a.Context != "" {
		a.Archive = filepath.Join(dir, "docker.tar")
		// Preserve build errors without uploading an old image as a fallback.
		if err := s.buildContainer(a); err != nil {
			return "", err
		}
	}
	return a.Archive, nil
}

// containerPaths resolves all local inputs relative to the selected deployment file.
func (s *session) containerPaths(a model.ContainerSource) model.ContainerSource {
	root := filepath.Dir(s.projectPath())
	// Empty or absolute paths preserve their meaning instead of becoming an implicit context.
	if a.Context != "" && !filepath.IsAbs(a.Context) {
		a.Context = filepath.Join(root, a.Context)
	}
	// Archives follow the same project-relative rule as native compiled artifacts.
	if a.Archive != "" && !filepath.IsAbs(a.Archive) {
		a.Archive = filepath.Join(root, a.Archive)
	}
	return a
}

// validateContainerInput is safe for offline validate and does not require Docker.
func validateContainerInput(a model.ContainerSource) error {
	// The same source-mode rules apply to primary and sidecar containers.
	if err := config.ValidateContainerSource(a); err != nil {
		return err
	}
	// Prebuilt archives are inspected without invoking the Docker daemon.
	if a.Archive != "" {
		_, err := artifact.ContainerImage(a.Archive, a.Architecture)
		return err
	}
	info, err := os.Stat(a.Context)
	// An explicit build context must be an existing directory.
	if err != nil || !info.IsDir() {
		return model.Err("CONTAINER_CONTEXT", "Container context must be an existing directory")
	}
	info, err = os.Stat(filepath.Join(a.Context, defaultValue(a.Dockerfile, "Dockerfile")))
	// Require the standard Dockerfile rather than guessing a build system or running project hooks.
	if err != nil || !info.Mode().IsRegular() {
		return model.Err("CONTAINER_CONTEXT", "Container context requires a Dockerfile")
	}
	return validateContainerRecipePath(a)
}

// validateContainerRecipePath prevents a recipe symlink from escaping its selected build context.
func validateContainerRecipePath(a model.ContainerSource) error {
	root, err := filepath.EvalSymlinks(a.Context)
	// A broken context cannot authorize a different recipe root.
	if err != nil {
		return err
	}
	recipe, err := filepath.EvalSymlinks(filepath.Join(a.Context, defaultValue(a.Dockerfile, "Dockerfile")))
	// A dangling recipe remains an invalid build input.
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(root, recipe)
	// Only regular files below the explicit context can become executable build instructions.
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return model.Err("CONTAINER_CONTEXT", "Dockerfile must stay inside its container context")
	}
	return nil
}

// buildContainer builds the reviewed local recipe with the operator-selected builder.
func (s *session) buildContainer(a model.ContainerSource) error {
	program, args, err := containerBuildInvocation(os.Getenv("HOSTLIER_CONTAINER_BUILDER"), a)
	// Unsupported choices never execute a different local builder.
	if err != nil {
		return err
	}
	fmt.Fprintf(s.errOut, "Building container locally for linux/%s\n", a.Architecture)
	command := exec.CommandContext(s.ctx, program, args...)
	command.Stdout, command.Stderr = s.errOut, s.errOut
	// A failed build cannot upload an older or substituted image.
	if err := command.Run(); err != nil {
		return model.Err("CONTAINER_BUILD", "Local container build failed; verify the selected builder is running and inspect the build output")
	}
	return nil
}

// containerBuildInvocation preserves the verified archive pipeline across supported builders.
func containerBuildInvocation(builder string, a model.ContainerSource) (string, []string, error) {
	// Standalone BuildKit can run without a Docker daemon and honors its normal BUILDKIT_HOST setting.
	if builder == "buildkit" {
		args := []string{"build", "--frontend", "dockerfile.v0", "--local", "context=" + a.Context, "--local", "dockerfile=" + a.Context, "--opt", "filename=" + defaultValue(a.Dockerfile, "Dockerfile"), "--opt", "platform=linux/" + a.Architecture, "--output", "type=docker,name=hostlier-local:build,dest=" + a.Archive}
		return "buildctl", args, nil
	}
	// Keep Docker Buildx as the default for existing CLI projects.
	if builder != "" && builder != "docker" {
		return "", nil, model.Err("CONTAINER_BUILD", "HOSTLIER_CONTAINER_BUILDER must be docker or buildkit")
	}
	args := []string{"buildx", "build", "--platform", "linux/" + a.Architecture, "--provenance=false", "--output", "type=docker,dest=" + a.Archive}
	// Monorepo apps keep their full workspace context while selecting their own reviewed recipe.
	if a.Dockerfile != "" {
		args = append(args, "--file", filepath.Join(a.Context, a.Dockerfile))
	}
	return "docker", append(args, a.Context), nil
}
