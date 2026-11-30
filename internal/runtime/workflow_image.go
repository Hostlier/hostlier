package runtime

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"hostlier/internal/model"
	"hostlier/internal/packageexec"
)

// workflowImageName gives each run an independently removable local containerd image reference.
func (k *K3s) workflowImageName(run model.WorkflowExecution) string {
	return "hostlier.local/workflow-" + k.base.owner + "/" + run.ID + ":pinned"
}

// workflowImage builds a scratch image from approved static Go bytes without executing a host build.
func workflowImage(run model.WorkflowExecution) (v1.Image, error) {
	data, err := readWorkflowProgram(run)
	// Code identity and static linking must be verified before image construction.
	if err != nil {
		return nil, err
	}
	var layerBytes bytes.Buffer
	writer := tar.NewWriter(&layerBytes)
	// The only image file is the pinned executable; scratch data lives in an emptyDir volume.
	if err = writer.WriteHeader(&tar.Header{Name: "workflow", Mode: 0555, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
		return nil, err
	}
	// Preserve the exact pinned executable bytes in the only image layer.
	if _, err = writer.Write(data); err != nil {
		return nil, err
	}
	// A complete tar footer is required before constructing a layer.
	if err = writer.Close(); err != nil {
		return nil, err
	}
	layer, err := tarball.LayerFromReader(bytes.NewReader(layerBytes.Bytes()))
	// Image construction errors cannot fall back to a registry tag.
	if err != nil {
		return nil, err
	}
	image, err := mutate.AppendLayers(empty.Image, layer)
	// A failed layer append cannot produce an empty executable image.
	if err != nil {
		return nil, err
	}
	configuration, err := image.ConfigFile()
	// Preserve RootFS diff IDs and history created by AppendLayers.
	if err != nil {
		return nil, err
	}
	configuration.Architecture, configuration.OS = runtime.GOARCH, "linux"
	configuration.Config = v1.Config{User: "65532:65532", WorkingDir: "/work", Entrypoint: []string{"/workflow"}, Env: []string{"TMPDIR=/work", "HOME=/work"}}
	return mutate.ConfigFile(image, configuration)
}

// readWorkflowProgram refuses redirected, changed, dynamic or wrong-platform executables.
func readWorkflowProgram(run model.WorkflowExecution) ([]byte, error) {
	info, err := os.Lstat(run.ProgramPath)
	// The pinned artifact is private data, not a symlink or shared executable installation.
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 128<<20 {
		return nil, errors.New("invalid pinned workflow program")
	}
	data, err := os.ReadFile(run.ProgramPath)
	// Unreadable code cannot be replaced with another installed package.
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(data)
	// Recheck the approved digest at the runtime boundary.
	if hex.EncodeToString(digest[:]) != run.Digest {
		return nil, errors.New("workflow program digest changed")
	}
	// Reject code that cannot run on the verified local node.
	if err := packageexec.CheckPlatform(data, packageexec.Platform{OS: "linux", Arch: runtime.GOARCH}); err != nil {
		return nil, err
	}
	return data, checkStaticWorkflow(data)
}

// checkStaticWorkflow verifies that the image needs no undeclared runtime libraries.
func checkStaticWorkflow(data []byte) error {
	file, err := elf.NewFile(bytes.NewReader(data))
	// Invalid executable metadata cannot establish static linking.
	if err != nil {
		return err
	}
	defer file.Close()
	// A scratch image cannot provide a dynamic loader or host libraries.
	for _, program := range file.Progs {
		// Scratch images provide no dynamic loader or host library fallback.
		if program.Type == elf.PT_INTERP {
			return errors.New("workflow programs require CGO_ENABLED=0 static linking")
		}
	}
	return nil
}

// importWorkflowImage uses the existing local containerd boundary and removes its temporary archive.
func (k *K3s) importWorkflowImage(ctx context.Context, run model.WorkflowExecution) error {
	image, err := workflowImage(run)
	// Build and verify the image before touching containerd.
	if err != nil {
		return err
	}
	directory := k.workflowImageDirectory(run)
	// A deterministic owned path lets restart cleanup reclaim interrupted image preparation.
	if err := os.Mkdir(directory, 0700); err != nil {
		return err
	}
	defer os.RemoveAll(directory)
	reference, err := name.NewTag(k.workflowImageName(run))
	// Only the generated per-run image reference may be imported.
	if err != nil {
		return err
	}
	path := filepath.Join(directory, "image.tar")
	// A complete local archive is required before import starts.
	if err := tarball.WriteToFile(path, reference, image); err != nil {
		return err
	}
	return k.workflowCommand(ctx, []string{"ctr", "-n", "k8s.io", "images", "import", path}, nil, io.Discard)
}

// workflowImageDirectory belongs to exactly one durable run and is never supplied by a caller.
func (k *K3s) workflowImageDirectory(run model.WorkflowExecution) string {
	return filepath.Join(k.options.StateDir, ".workflow-image-"+run.ID)
}

// workflowCommand supplies the single streaming process boundary used by pod attachment and image management.
func (k *K3s) workflowCommand(ctx context.Context, args []string, input io.Reader, output io.Writer) error {
	// Tests inject transport without granting a real cluster or host execution capability.
	if k.options.WorkflowCommand != nil {
		return k.options.WorkflowCommand(ctx, args, input, output)
	}
	command := exec.CommandContext(ctx, k.options.KubeBinary, args...)
	command.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root", "KUBECTL_KUBERC=false"}
	command.Stdin, command.Stdout, command.Stderr = input, output, io.Discard
	// Private protocol data and author diagnostics never enter management API errors.
	if command.Run() != nil {
		return model.Err("WORKFLOW_TRANSPORT", "Private workflow transport failed")
	}
	return nil
}
