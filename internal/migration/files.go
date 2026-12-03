package migration

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
)

// Archive retains the typed inputs required by this migration step.
type Archive struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

// newArchivePath keeps this migration step within its validated recovery boundary.
func newArchivePath(dir, prefix string) (string, error) {
	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return filepath.Join(dir, prefix+"-"+hex.EncodeToString(random)+".tar"), nil
}

// safeAncestors rejects symlinked ancestry and special filesystem objects.
func safeAncestors(p string) error {
	var err error
	p, err = resolveSystemAlias(p)
	if err != nil {
		return err
	}

	info, err := os.Lstat(p)
	if os.IsNotExist(err) {
		parent := filepath.Dir(p)
		if parent == p {
			return err
		}
		return safeAncestors(parent)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("unsafe directory: %s", p)
	}
	if parent := filepath.Dir(p); parent != p {
		return safeAncestors(parent)
	}
	return nil
}

// resolveSystemAlias permits only the standard macOS-owned temporary root aliases.
func resolveSystemAlias(p string) (string, error) {
	if p == "/var" || p == "/tmp" {
		return filepath.EvalSymlinks(p)
	}
	return p, nil
}

// writeJSON keeps this migration step within its validated recovery boundary.
func writeJSON(p string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(p, data, 0600)
}

// writeFile atomically publishes a fully synchronized, privately staged record.
func writeFile(p string, data []byte, mode os.FileMode) error {
	if err := safeOutputFile(p); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".migration-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := writeStagedFile(f, data, mode); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), p); err != nil {
		return err
	}
	return syncDir(filepath.Dir(p))
}

// safeOutputFile refuses redirected metadata and unsafe directory ancestry.
func safeOutputFile(p string) error {
	if err := safeAncestors(filepath.Dir(p)); err != nil {
		return err
	}
	info, err := os.Lstat(p)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("unsafe file: %s", p)
	}
	return nil
}

// writeStagedFile flushes permissions and every byte before the rename boundary.
func writeStagedFile(f *os.File, data []byte, mode os.FileMode) error {
	defer f.Close()
	if err := f.Chmod(mode); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

// syncDir keeps this migration step within its validated recovery boundary.
func syncDir(p string) error {
	d, err := os.Open(p)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// hashFile streams a regular backup file into its journal checksum.
func hashFile(p string) (Archive, error) {
	var a Archive
	info, err := os.Lstat(p)
	if err != nil {
		return a, err
	}
	if !info.Mode().IsRegular() {
		return a, fmt.Errorf("archive must be a regular file")
	}
	f, err := os.Open(p)
	if err != nil {
		return a, err
	}
	defer f.Close()
	hash := sha256.New()
	a.Bytes, err = io.Copy(hash, f)
	if err != nil {
		return a, err
	}
	a.File = p
	a.SHA256 = hex.EncodeToString(hash.Sum(nil))
	return a, nil
}

// verifyArchive reads the entire file back and validates entry paths and links
// before any source or destination can be replaced.
func verifyArchive(a Archive) error {
	if err := verifyArchiveChecksum(a); err != nil {
		return err
	}
	f, err := os.Open(a.File)
	if err != nil {
		return err
	}
	defer f.Close()
	reader := tar.NewReader(f)
	// Bound repeated observations by completion, input exhaustion or cancellation.
	for {
		h, err := reader.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := validateArchiveHeader(h); err != nil {
			return err
		}
	}
}

// verifyArchiveChecksum binds the archive's full length and bytes to its journal entry.
func verifyArchiveChecksum(a Archive) error {
	if a.Bytes < 1024 {
		return fmt.Errorf("backup archive is incomplete")
	}
	actual, err := hashFile(a.File)
	if err != nil {
		return err
	}
	if actual.SHA256 != a.SHA256 || actual.Bytes != a.Bytes {
		return fmt.Errorf("backup checksum mismatch: %s", a.File)
	}
	return nil
}

// validateArchiveHeader confines regular data and links to the restored filesystem.
func validateArchiveHeader(h *tar.Header) error {
	if !safeArchivePath(h.Name) {
		return fmt.Errorf("unsafe backup entry")
	}
	switch h.Typeflag {
 case tar.TypeReg, tar.TypeGNUSparse, tar.TypeDir, tar.TypeXGlobalHeader:
		return nil
	case tar.TypeSymlink, tar.TypeLink:
		if !safeArchivePath(h.Linkname) {
			return fmt.Errorf("backup contains an escaping link")
		}
		return nil
	default:
		return fmt.Errorf("backup contains unsupported special file")
	}
}

// safeArchivePath keeps this migration step within its validated recovery boundary.
func safeArchivePath(p string) bool {
	if path.IsAbs(p) || strings.Contains(p, "\\") {
		return false
	}
	for _, segment := range strings.Split(p, "/") {
		if segment == ".." {
			return false
		}
	}
	return true
}

// createArchive keeps this migration step within its validated recovery boundary.
func createArchive(ctx context.Context, source, destination string) (Archive, error) {
	if err := safeAncestors(source); err != nil {
		return Archive{}, err
	}
	f, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return Archive{}, err
	}
	good := false
	defer func() {
		f.Close()
		if !good {
			os.Remove(destination)
		}
	}()
	cmd := exec.CommandContext(ctx, "tar", "--acls", "--xattrs", "--numeric-owner", "--sparse", "-cp", "-C", source, ".")
	cmd.Stdout = f
	if err := cmd.Run(); err != nil {
		return Archive{}, fmt.Errorf("cold volume archive failed: %w", err)
	}
	if err := f.Sync(); err != nil {
		return Archive{}, err
	}
	if err := f.Close(); err != nil {
		return Archive{}, err
	}
	a, err := hashFile(destination)
	if err != nil {
		return a, err
	}
	if err := verifyArchive(a); err != nil {
		return a, err
	}
	if err := syncDir(filepath.Dir(destination)); err != nil {
		return a, err
	}
	good = true
	return a, nil
}

// restoreArchive keeps this migration step within its validated recovery boundary.
func restoreArchive(ctx context.Context, a Archive, destination string, replace bool) error {
	if err := verifyArchive(a); err != nil {
		return err
	}
	if err := safeAncestors(destination); err != nil {
		return err
	}
	entries, err := os.ReadDir(destination)
	if err != nil {
		return err
	}
	if !replace && len(entries) > 0 {
		return fmt.Errorf("restore destination must be empty")
	}
	if replace {
		for _, entry := range entries {
			if err := os.RemoveAll(filepath.Join(destination, entry.Name())); err != nil {
				return err
			}
		}
	}
	cmd := exec.CommandContext(ctx, "tar", "--acls", "--xattrs", "--numeric-owner", "--same-owner", "--same-permissions", "-xp", "-f", a.File, "-C", destination)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("cold volume restore failed: %w", err)
	}
	// Flush data before handing a restored filesystem to another runtime.
	cmd = exec.CommandContext(ctx, "sync", "-f", destination)
	return cmd.Run()
}
