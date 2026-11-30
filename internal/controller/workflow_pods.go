package controller

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"hostlier/internal/model"
	"hostlier/internal/packageexec"
	"hostlier/internal/workflowrun"
)

// workflowPodExecutor reuses installed package verification while executing only through the pod runtime.
type workflowPodExecutor struct {
	root     string
	packages packageexec.Runner
	runtime  model.WorkflowRuntime
}

// directory is entirely controller-derived, so API input cannot select a host mount or executable path.
func (e *workflowPodExecutor) directory(id string) string {
	return filepath.Join(e.root, "workflow-programs", id)
}

// Prepare retains immutable code for restart and failed-run recovery without executing it.
func (e *workflowPodExecutor) Prepare(ctx context.Context, run workflowrun.Run) error {
	path, _, cleanup, err := e.packages.Snapshot(run.Request.Package, run.Request.Digest)
	// Snapshot failure must not fall back to a mutable installed path.
	if err != nil {
		return err
	}
	defer cleanup()
	data, err := os.ReadFile(path)
	// Read only the validated immutable package snapshot.
	if err != nil {
		return err
	}
	// Reject programs that cannot execute in the scratch pod image.
	if err := staticWorkflowProgram(data); err != nil {
		return err
	}
	// The shared pin root must be private before creating any run directory.
	if err := privateWorkflowDirectory(filepath.Join(e.root, "workflow-programs")); err != nil {
		return err
	}
	directory := e.directory(run.ID)
	// Each execution's recovery bytes have a separate private directory.
	if err := privateWorkflowDirectory(directory); err != nil {
		return err
	}
	return pinWorkflowProgram(filepath.Join(directory, "program"), data, run.Request.Digest)
}

// staticWorkflowProgram verifies scratch-image compatibility without loading user code into the controller.
func staticWorkflowProgram(data []byte) error {
	// The executable must target the local controller's Linux architecture.
	if err := packageexec.CheckPlatform(data, packageexec.Platform{OS: "linux", Arch: runtime.GOARCH}); err != nil {
		return err
	}
	file, err := elf.NewFile(bytes.NewReader(data))
	// Invalid ELF bytes cannot become an executable image layer.
	if err != nil {
		return err
	}
	defer file.Close()
	// Dynamic loaders would require an undeclared image dependency.
	for _, program := range file.Progs {
		// A dynamic loader would introduce an undeclared runtime dependency.
		if program.Type == elf.PT_INTERP {
			return errors.New("build workflow programs with CGO_ENABLED=0")
		}
	}
	return nil
}

// privateWorkflowDirectory rejects redirected or shared artifact storage.
func privateWorkflowDirectory(path string) error {
	// Existing directories are validated instead of being silently replaced.
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	// Reject shared directories and symlink redirection before pinning code.
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("unsafe workflow artifact directory")
	}
	return syncWorkflowDirectory(filepath.Dir(path))
}

// pinWorkflowProgram makes admission retryable after a crash between pinning and journal creation.
func pinWorkflowProgram(path string, data []byte, digest string) error {
	info, err := os.Lstat(path)
	// Existing pins may be reused only when their immutable bytes still match.
	if err == nil {
		return verifyWorkflowPin(path, info, digest)
	}
	// Only a genuinely absent pin may be created from new bytes.
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".pin-")
	// Stage complete bytes in the same directory for atomic publication.
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	syncErr := file.Sync()
	closeErr := file.Close()
	// Failed writes leave no partially pinned program for a later idempotent start.
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return err
	}
	// Publish the durable file before acknowledging the run's admission.
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	return syncWorkflowDirectory(filepath.Dir(path))
}

// syncWorkflowDirectory persists directory entries before the controller acknowledges admission.
func syncWorkflowDirectory(path string) error {
	directory, err := os.Open(path)
	// A missing directory cannot prove that its newly pinned code survived a crash.
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

// reconcilePins releases artifacts staged before a crash that preceded durable run admission.
func (e *workflowPodExecutor) reconcilePins(journal workflowrun.Journal) error {
	root := filepath.Join(e.root, "workflow-programs")
	// Recovery cleanup must never traverse a redirected or shared artifact root.
	if err := privateWorkflowDirectory(root); err != nil {
		return err
	}
	entries, err := os.ReadDir(root)
	// Unreadable private storage requires inspection before starting more work.
	if err != nil {
		return err
	}
	// Only controller-generated run directories participate in recovery cleanup.
	for _, entry := range entries {
		// Stop reconciliation if ownership or storage can no longer be established.
		if err := e.reconcilePin(journal, entry.Name()); err != nil {
			return err
		}
	}
	return nil
}

// reconcilePin authenticates durable ownership before deleting one abandoned admission artifact.
func (e *workflowPodExecutor) reconcilePin(journal workflowrun.Journal, id string) error {
	decoded, err := hex.DecodeString(id)
	// Unknown administrative files are not owned by the workflow executor.
	if err != nil || len(decoded) != 32 || strings.ToLower(id) != id {
		return nil
	}
	run, err := journal.GetWorkflowRun(id)
	// A database error cannot authorize deleting recovery code.
	if err != nil && !errors.Is(err, workflowrun.ErrNotFound) {
		return err
	}
	// Terminal successful or cancelled runs no longer require their original executable.
	if errors.Is(err, workflowrun.ErrNotFound) || run.Status == "succeeded" || run.Status == "cancelled" {
		return e.Release(workflowrun.Run{ID: id})
	}
	return nil
}

// verifyWorkflowPin authenticates an existing private artifact before idempotent admission.
func verifyWorkflowPin(path string, info os.FileInfo, digest string) error {
	// Symlinks and shared bytes cannot serve as immutable recovery code.
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return errors.New("unsafe workflow artifact")
	}
	prior, err := os.ReadFile(path)
	// Never treat an unreadable pin as a reusable program.
	if err != nil {
		return err
	}
	sum := sha256.Sum256(prior)
	// The original approved digest survives later package replacement.
	if hex.EncodeToString(sum[:]) != digest {
		return errors.New("workflow artifact changed")
	}
	return nil
}

// execution supplies the same pinned artifact and limits to creation and cleanup.
func (e *workflowPodExecutor) execution(run workflowrun.Run) model.WorkflowExecution {
	return model.WorkflowExecution{ID: run.ID, Attempt: run.Attempt, ProgramPath: filepath.Join(e.directory(run.ID), "program"), Digest: run.Request.Digest, CPU: run.Request.CPU, Memory: run.Request.Memory, TimeoutSeconds: run.Request.Timeout}
}

// Execute delegates all user code to the runtime's private pod implementation.
func (e *workflowPodExecutor) Execute(ctx context.Context, run workflowrun.Run, input io.Reader, output io.Writer) error {
	return e.runtime.ExecuteWorkflow(ctx, e.execution(run), input, output)
}

// Cleanup confirms remote resource release; source pins survive failed attempts for later resume.
func (e *workflowPodExecutor) Cleanup(ctx context.Context, run workflowrun.Run) error {
	return e.runtime.CleanupWorkflow(ctx, e.execution(run))
}

// Release removes only one run's private code pin after terminal resource cleanup.
func (e *workflowPodExecutor) Release(run workflowrun.Run) error {
	return os.RemoveAll(e.directory(run.ID))
}
