package runtime

import (
	"context"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"hostlier/internal/artifact"
	"hostlier/internal/model"
)

// artifactStore locates content retained alongside controller deployment revisions.
func (r *Runtime) artifactStore() artifact.Store {
	return artifact.Store{Root: filepath.Join(r.options.StateDir, "artifacts")}
}

// inspectArtifact validates retained image identity before approval.
func (r *Runtime) inspectArtifact(image string) (model.ImageInfo, error) {
	receipt, err := r.artifactStore().Inspect(image)
	// Platform mismatch must be rejected before approval.
	if err == nil {
		err = artifactPlatform(receipt)
	}
	return model.ImageInfo{Image: receipt.Image, Digest: receipt.Image}, err
}

// artifactPlatform rejects images built for a different server architecture.
func artifactPlatform(receipt artifact.Result) error {
	image, err := tarball.ImageFromPath(receipt.Path, nil)
	// A corrupt archive must not be passed to a privileged importer.
	if err != nil {
		return err
	}
	config, err := image.ConfigFile()
	// Explicit platform checks avoid silent emulation or wrong-architecture launches.
	if err != nil || config.OS != "linux" || config.Architecture != runtime.GOARCH {
		return model.Err("ARTIFACT_PLATFORM", "Prepared artifact does not target this Linux server architecture")
	}
	return nil
}

// importGroupArtifacts loads precompiled images directly into k3s containerd.
func (k *K3s) importGroupArtifacts(ctx context.Context, p model.Project) error {
	images := []string{p.Image}
	// Every sidecar has the same artifact support as the primary workload.
	for _, m := range p.Sidecars {
		images = append(images, m.Image)
	}
	// Registry images continue through the normal kubelet image-pull path.
	for _, image := range images {
		// Import only images that came through the verified artifact store.
		if !artifact.IsImage(image) {
			continue
		}
		receipt, err := k.base.artifactStore().Inspect(image)
		// Missing or modified content must not trigger an external registry fallback.
		if err != nil {
			return err
		}
		// The initial backend is a single local k3s server with a known architecture.
		if err = artifactPlatform(receipt); err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, k.options.KubeBinary, "ctr", "-n", "k8s.io", "images", "import", "--digests", receipt.Path)
		// Import never invokes Docker Engine or executes the artifact.
		if err = cmd.Run(); err != nil {
			return model.Err("ARTIFACT_IMPORT", "k3s containerd image import failed")
		}
	}
	return nil
}
