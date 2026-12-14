package runtime

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path"
	"strings"
	"time"

	"hostlier/internal/model"
)

// volumeBackupHelperImage pins an immutable multiarchitecture busybox helper by digest.
const volumeBackupHelperImage = collectorTrustHelper

type volCountingWriter struct {
	w io.Writer
	n int64
}

func (c *volCountingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func randomHex8() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

const maxVolumeTarEntries = 200000

func safeTarRelPath(name string) (string, bool) {
	if name == "" || strings.ContainsAny(name, "\\\x00") || path.IsAbs(name) {
		return "", false
	}
	// Reject raw traversal segments before lexical cleaning so symlink+.. sequences never escape during extraction.
	for _, seg := range strings.Split(name, "/") {
		if seg == ".." {
			return "", false
		}
	}
	clean := path.Clean(name)
	if clean == "." {
		return ".", true
	}
	if clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", false
	}
	return clean, true
}

// hasSymlinkParent reports whether any proper parent prefix of clean is recorded in symlinks.
func hasSymlinkParent(clean string, symlinks map[string]string) bool {
	for dir := path.Dir(clean); dir != "." && dir != "/"; dir = path.Dir(dir) {
		if _, ok := symlinks[dir]; ok {
			return true
		}
	}
	return false
}

// walkTarPath resolves rel from base component-by-component following any symlink encountered before collapsing "..".
func walkTarPath(base, rel string, symlinks map[string]string, hops *int) (string, bool) {
	if rel == "" || strings.ContainsAny(rel, "\\\x00") || path.IsAbs(rel) {
		return "", false
	}
	cur := base
	if cur == "." {
		cur = ""
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			if cur == "" {
				return "", false
			}
			if idx := strings.LastIndex(cur, "/"); idx >= 0 {
				cur = cur[:idx]
			} else {
				cur = ""
			}
			continue
		}
		next := seg
		if cur != "" {
			next = cur + "/" + seg
		}
		if target, isLink := symlinks[next]; isLink {
			*hops++
			if *hops > 40 {
				return "", false
			}
			resolved, ok := walkTarPath(cur, target, symlinks, hops)
			if !ok {
				return "", false
			}
			cur = resolved
			continue
		}
		cur = next
	}
	return cur, true
}

// resolveTarSymlinkTarget iteratively resolves relative symlink chains within the archive root,
// rejecting loops or any intermediate/final step that escapes root.
func resolveTarSymlinkTarget(entry, linkname string, symlinks map[string]string) bool {
	hops := 0
	_, ok := walkTarPath(path.Dir(entry), linkname, symlinks, &hops)
	return ok
}

// ValidateVolumeTar scans an entire tar stream and rejects corrupt archives, path traversal,
// escaping symlinks/hardlinks (including chained/symlink+..), SUID/SGID bits, type-changing duplicates,
// and unsupported special device files.
func ValidateVolumeTar(src io.Reader) error {
	tr := tar.NewReader(src)
	symlinks := map[string]string{}
	regularFiles := map[string]bool{}
	entryTypes := map[string]byte{}
	entries := 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return model.Err("VOLUME_ARCHIVE", "Corrupt volume backup archive")
		}
		entries++
		if entries > maxVolumeTarEntries {
			return model.Err("VOLUME_ARCHIVE", "Volume backup archive exceeds maximum entry count")
		}
		if hdr.Typeflag == tar.TypeXHeader || hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeGNULongName || hdr.Typeflag == tar.TypeGNULongLink {
			continue
		}
		clean, ok := safeTarRelPath(hdr.Name)
		if !ok {
			return model.Err("VOLUME_ARCHIVE", "Unsafe path in volume backup archive")
		}
		if clean != "." && hasSymlinkParent(clean, symlinks) {
			return model.Err("VOLUME_ARCHIVE", "Path traverses symlink in volume backup archive")
		}
		if hdr.Mode&0o6000 != 0 {
			return model.Err("VOLUME_ARCHIVE", "Setuid/setgid mode bits are not allowed in volume backup archive")
		}
		normType := hdr.Typeflag
		if normType == tar.TypeRegA || normType == tar.TypeGNUSparse {
			normType = tar.TypeReg
		}
		if prev, seen := entryTypes[clean]; seen && prev != normType {
			return model.Err("VOLUME_ARCHIVE", "Archive entry changes file type on duplicate path")
		}
		entryTypes[clean] = normType
		switch normType {
		case tar.TypeReg:
			if clean == "." {
				return model.Err("VOLUME_ARCHIVE", "Unsafe path in volume backup archive")
			}
			regularFiles[clean] = true
		case tar.TypeDir:
		case tar.TypeSymlink:
			if clean == "." || hdr.Linkname == "" || path.IsAbs(hdr.Linkname) || strings.ContainsAny(hdr.Linkname, "\\\x00") {
				return model.Err("VOLUME_ARCHIVE", "Unsafe symlink in volume backup archive")
			}
			if !resolveTarSymlinkTarget(clean, hdr.Linkname, symlinks) {
				return model.Err("VOLUME_ARCHIVE", "Symlink escapes volume root")
			}
			symlinks[clean] = hdr.Linkname
		case tar.TypeLink:
			linkClean, linkOK := safeTarRelPath(hdr.Linkname)
			if !linkOK || linkClean == "." || hasSymlinkParent(linkClean, symlinks) || !regularFiles[linkClean] {
				return model.Err("VOLUME_ARCHIVE", "Unsafe hardlink in volume backup archive")
			}
			regularFiles[clean] = true
		default:
			return model.Err("VOLUME_ARCHIVE", "Unsupported special file in volume backup archive")
		}
	}
	for entry, target := range symlinks {
		if !resolveTarSymlinkTarget(entry, target, symlinks) {
			return model.Err("VOLUME_ARCHIVE", "Symlink escapes volume root")
		}
	}
	return nil
}

// BackupVolumeTo verifies K3s PVC ownership and streams a tar archive from a digest-pinned isolated helper pod.
func (k *K3s) BackupVolumeTo(ctx context.Context, app, volume string, dst io.Writer) (int64, error) {
	ns := k.namespace(app)
	claim := "data-" + volume
	pvc, err := k.get(ctx, "pvc", claim, ns)
	if err != nil || pvc == nil {
		return 0, model.Err("VOLUME_UNAVAILABLE", "Application volume claim not found")
	}
	if !k.owned(pvc) {
		return 0, model.Err("OWNERSHIP", "Volume claim belongs to another owner")
	}
	helper, cleanup, err := k.startVolumeHelperPod(ctx, app, ns, claim, true)
	if err != nil {
		return 0, err
	}
	defer cleanup()
	cw := &volCountingWriter{w: dst}
	if err = k.kubectlStream(ctx, []string{"exec", "-n", ns, "pod/" + helper, "--", "tar", "--numeric-owner", "-cf", "-", "-C", "/data", "."}, nil, cw); err != nil {
		return 0, err
	}
	if cw.n == 0 {
		return 0, model.Err("BACKUP_LIMIT", "Volume backup archive is empty")
	}
	return cw.n, nil
}

// RestoreVolumeFrom validates the tar archive, verifies K3s PVC ownership, and performs a stage-and-swap
// restore inside an isolated digest-pinned helper pod so corrupt streams never wipe existing volume data.
func (k *K3s) RestoreVolumeFrom(ctx context.Context, app, volume string, src io.Reader, size int64) error {
	if size <= 0 {
		return model.Err("BACKUP_LIMIT", "Volume backup archive is empty")
	}
	if seeker, ok := src.(io.ReadSeeker); ok {
		if err := ValidateVolumeTar(seeker); err != nil {
			return err
		}
		if _, err := seeker.Seek(0, io.SeekStart); err != nil {
			return err
		}
	} else {
		// Never skip archive validation on non-seekable streams: spool to a private temporary file and validate first.
		spool, err := os.CreateTemp("", "hostlier-vol-validate-*.tar")
		if err != nil {
			return model.Err("VOLUME_ARCHIVE", "Cannot spool volume archive for validation")
		}
		spoolPath := spool.Name()
		defer func() {
			_ = spool.Close()
			_ = os.Remove(spoolPath)
		}()
		_ = spool.Chmod(0600)
		copied, err := io.Copy(spool, io.LimitReader(src, size+1))
		if err != nil || copied > size {
			return model.Err("VOLUME_ARCHIVE", "Volume backup archive size mismatch")
		}
		if _, err := spool.Seek(0, io.SeekStart); err != nil {
			return err
		}
		if err := ValidateVolumeTar(spool); err != nil {
			return err
		}
		if _, err := spool.Seek(0, io.SeekStart); err != nil {
			return err
		}
		src = spool
	}
	ns := k.namespace(app)
	claim := "data-" + volume
	pvc, err := k.get(ctx, "pvc", claim, ns)
	if err != nil || pvc == nil {
		return model.Err("VOLUME_UNAVAILABLE", "Application volume claim not found")
	}
	if !k.owned(pvc) {
		return model.Err("OWNERSHIP", "Volume claim belongs to another owner")
	}
	helper, cleanup, err := k.startVolumeHelperPod(ctx, app, ns, claim, false)
	if err != nil {
		return err
	}
	defer cleanup()
	const k3sStageSwapScript = `set -e
stage=$(mktemp -d /data/.hostlier-restore-stage.XXXXXX)
prev=""
cleanup() { rm -rf "$stage"; }
trap cleanup EXIT
tar --numeric-owner -xpf - -C "$stage"
prev=$(mktemp -d /data/.hostlier-restore-prev.XXXXXX)
for item in /data/* /data/.[!.]* /data/..?*; do
  [ -e "$item" ] || [ -L "$item" ] || continue
  [ "$item" = "$stage" ] || [ "$item" = "$prev" ] && continue
  mv "$item" "$prev/"
done
if ! (for item in "$stage"/* "$stage"/.[!.]* "$stage"/..?*; do
  [ -e "$item" ] || [ -L "$item" ] || continue
  mv "$item" /data/
done); then
  for item in "$prev"/* "$prev"/.[!.]* "$prev"/..?*; do
    [ -e "$item" ] || [ -L "$item" ] || continue
    mv "$item" /data/ || true
  done
  rm -rf "$prev" "$stage"
  trap - EXIT
  exit 1
fi
rm -rf "$prev" "$stage"
trap - EXIT`
	return k.kubectlStream(ctx, []string{"exec", "-i", "-n", ns, "pod/" + helper, "--", "sh", "-ec", k3sStageSwapScript}, src, io.Discard)
}

func (k *K3s) startVolumeHelperPod(ctx context.Context, app, ns, claim string, readOnly bool) (string, func(), error) {
	sum := sha256.Sum256([]byte(app + "/" + claim + "/" + time.Now().String() + "/" + randomHex8()))
	helper := "volbackup-" + hex.EncodeToString(sum[:])[:12]
	capsAdd := []string{"DAC_OVERRIDE"}
	if !readOnly {
		capsAdd = []string{"CHOWN", "DAC_OVERRIDE", "FOWNER"}
	}
	pod := map[string]any{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata":   k.metadata(app, helper),
		"spec": map[string]any{
			"restartPolicy":                "Never",
			"automountServiceAccountToken": false,
			"containers": []any{map[string]any{
				"name":            "helper",
				"image":           volumeBackupHelperImage,
				"imagePullPolicy": "IfNotPresent",
				"command":         []string{"sh", "-c", "sleep 3600"},
				"securityContext": map[string]any{
					"runAsUser":                0,
					"runAsGroup":               0,
					"readOnlyRootFilesystem":   true,
					"allowPrivilegeEscalation": false,
					"seccompProfile":           map[string]string{"type": "RuntimeDefault"},
					"capabilities": map[string]any{
						"drop": []string{"ALL"},
						"add":  capsAdd,
					},
				},
				"resources": map[string]any{
					"requests": map[string]any{"cpu": "25m", "memory": "32Mi"},
					"limits":   map[string]any{"cpu": "500m", "memory": "256Mi"},
				},
				"volumeMounts": []any{map[string]any{
					"name":      "data",
					"mountPath": "/data",
					"readOnly":  readOnly,
				}},
			}},
			"volumes": []any{map[string]any{
				"name":                  "data",
				"persistentVolumeClaim": map[string]string{"claimName": claim},
			}},
		},
	}
	if err := k.apply(ctx, pod); err != nil {
		return "", nil, err
	}
	cleanup := func() {
		cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = k.run(cctx, []string{"delete", "pod", helper, "-n", ns, "--ignore-not-found=true", "--wait=false"}, nil)
	}
	if _, err := k.run(ctx, []string{"wait", "--for=condition=Ready", "pod/" + helper, "-n", ns, "--timeout=120s"}, nil); err != nil {
		cleanup()
		return "", nil, err
	}
	return helper, cleanup, nil
}

func (k *K3s) kubectlStream(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	fixed := append([]string{"kubectl", "--kubeconfig=" + k.options.Kubeconfig, "--context=default"}, args...)
	if k.options.KubeRun != nil {
		var inBytes []byte
		if stdin != nil {
			var err error
			inBytes, err = io.ReadAll(stdin)
			if err != nil {
				return err
			}
		}
		out, err := k.options.KubeRun(ctx, fixed, inBytes)
		if err != nil {
			return err
		}
		if stdout != nil {
			_, err = stdout.Write(out)
		}
		return err
	}
	cmd := exec.CommandContext(ctx, k.options.KubeBinary, fixed...)
	cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root", "KUBECTL_KUBERC=false"}
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return model.Err("RUNTIME_KUBERNETES", "Kubernetes volume backup operation failed")
	}
	return nil
}
