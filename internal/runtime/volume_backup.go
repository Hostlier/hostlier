package runtime

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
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

// tarFileMode preserves standard Unix permission bits plus setuid, setgid, and sticky bits.
func tarFileMode(mode int64) os.FileMode {
	m := os.FileMode(mode & 0777)
	if mode&04000 != 0 {
		m |= os.ModeSetuid
	}
	if mode&02000 != 0 {
		m |= os.ModeSetgid
	}
	if mode&01000 != 0 {
		m |= os.ModeSticky
	}
	return m
}

func safeTarRelPath(name string) (string, bool) {
	if name == "" {
		return "", false
	}
	if strings.Contains(name, "\\") || path.IsAbs(name) {
		return "", false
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

// resolveTarSymlinkTarget iteratively resolves relative symlink chains within the archive root,
// rejecting loops or any intermediate/final step that escapes root.
func resolveTarSymlinkTarget(entry, linkname string, symlinks map[string]string) bool {
	if linkname == "" || path.IsAbs(linkname) || strings.Contains(linkname, "\\") {
		return false
	}
	cur := path.Clean(path.Join(path.Dir(entry), linkname))
	if cur == ".." || strings.HasPrefix(cur, "../") || path.IsAbs(cur) {
		return false
	}
	for hops := 0; hops < 40; hops++ {
		parts := strings.Split(cur, "/")
		rewritten := false
		for i := range parts {
			prefix := strings.Join(parts[:i+1], "/")
			target, isLink := symlinks[prefix]
			if !isLink {
				continue
			}
			tail := strings.Join(parts[i+1:], "/")
			next := path.Clean(path.Join(path.Dir(prefix), target, tail))
			if next == ".." || strings.HasPrefix(next, "../") || path.IsAbs(next) {
				return false
			}
			cur = next
			rewritten = true
			break
		}
		if !rewritten {
			return true
		}
	}
	return false
}

// ValidateVolumeTar scans an entire tar stream and rejects corrupt archives, path traversal,
// escaping symlinks/hardlinks (including chained symlinks), and unsupported special device files.
func ValidateVolumeTar(src io.Reader) error {
	tr := tar.NewReader(src)
	symlinks := map[string]string{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return model.Err("VOLUME_ARCHIVE", "Corrupt volume backup archive")
		}
		clean, ok := safeTarRelPath(hdr.Name)
		if !ok {
			return model.Err("VOLUME_ARCHIVE", "Unsafe path in volume backup archive")
		}
		if clean != "." && hasSymlinkParent(clean, symlinks) {
			return model.Err("VOLUME_ARCHIVE", "Path traverses symlink in volume backup archive")
		}
		switch hdr.Typeflag {
		case tar.TypeReg, tar.TypeRegA, tar.TypeGNUSparse, tar.TypeDir, tar.TypeXHeader, tar.TypeXGlobalHeader, tar.TypeGNULongName, tar.TypeGNULongLink:
		case tar.TypeSymlink:
			if hdr.Linkname == "" || path.IsAbs(hdr.Linkname) || strings.Contains(hdr.Linkname, "\\") {
				return model.Err("VOLUME_ARCHIVE", "Unsafe symlink in volume backup archive")
			}
			resolved := path.Clean(path.Join(path.Dir(clean), hdr.Linkname))
			if resolved == ".." || strings.HasPrefix(resolved, "../") || path.IsAbs(resolved) {
				return model.Err("VOLUME_ARCHIVE", "Symlink escapes volume root")
			}
			symlinks[clean] = hdr.Linkname
		case tar.TypeLink:
			linkClean, linkOK := safeTarRelPath(hdr.Linkname)
			if !linkOK || linkClean == "." || hasSymlinkParent(linkClean, symlinks) {
				return model.Err("VOLUME_ARCHIVE", "Unsafe hardlink in volume backup archive")
			}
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

// BackupVolumeTo verifies Docker ownership labels and streams a safe tar archive of the volume.
// On Linux hosts where the volume Mountpoint is directly readable it streams from disk;
// on Docker Desktop / remote daemons it falls back to an isolated NetworkMode=none helper container.
func (r *Runtime) BackupVolumeTo(ctx context.Context, app, volume string, dst io.Writer) (int64, error) {
	name := "hostlier-" + r.owner + "-" + app + "-" + volume
	var info struct {
		Labels     map[string]string
		Mountpoint string
	}
	if err := r.api(ctx, "GET", "/volumes/"+name, nil, &info, nil); err != nil {
		return 0, err
	}
	if !r.owned(info.Labels, app) {
		return 0, model.Err("OWNERSHIP", "Volume belongs to another owner")
	}
	if info.Mountpoint != "" {
		if st, statErr := os.Stat(info.Mountpoint); statErr == nil && st.IsDir() {
			return archiveDirectoryToTar(ctx, info.Mountpoint, dst)
		}
	}
	return r.backupVolumeViaContainer(ctx, app, name, dst)
}

// RestoreVolumeFrom ensures the owned Docker volume exists and atomically stage-and-swaps
// a validated tar archive into the volume. Callers must stop the owning application first.
func (r *Runtime) RestoreVolumeFrom(ctx context.Context, app, volume string, src io.Reader, size int64) error {
	if size <= 0 {
		return model.Err("BACKUP_LIMIT", "Volume backup archive is empty")
	}
	name, err := r.ensureVolume(ctx, app, volume)
	if err != nil {
		return err
	}
	var info struct {
		Labels     map[string]string
		Mountpoint string
	}
	if err = r.api(ctx, "GET", "/volumes/"+name, nil, &info, nil); err != nil {
		return err
	}
	if !r.owned(info.Labels, app) {
		return model.Err("OWNERSHIP", "Volume belongs to another owner")
	}
	if info.Mountpoint != "" {
		if st, statErr := os.Stat(info.Mountpoint); statErr == nil && st.IsDir() {
			return extractTarToDirectory(ctx, info.Mountpoint, src)
		}
	}
	return r.restoreVolumeViaContainer(ctx, app, name, src, size)
}

// backupVolumeViaContainer streams a Docker volume archive through the Docker Engine archive API
// using an unstarted NetworkMode=none helper container (needed on macOS Docker Desktop / VM daemons).
func (r *Runtime) backupVolumeViaContainer(ctx context.Context, app, volName string, dst io.Writer) (int64, error) {
	if err := r.pullMember(ctx, volumeBackupHelperImage); err != nil {
		return 0, err
	}
	body := map[string]any{
		"Image":           volumeBackupHelperImage,
		"Cmd":             []string{"/bin/true"},
		"NetworkDisabled": true,
		"Labels":          r.labels(app),
		"HostConfig": map[string]any{
			"NetworkMode":    "none",
			"ReadonlyRootfs": true,
			"SecurityOpt":    []string{"no-new-privileges:true"},
			"CapDrop":        []string{"ALL"},
			"Binds":          []string{volName + ":/data:ro"},
		},
	}
	var created struct {
		ID string `json:"Id"`
	}
	if err := r.api(ctx, "POST", "/containers/create", body, &created, nil); err != nil {
		return 0, err
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = r.api(cctx, "DELETE", "/containers/"+created.ID+"?force=true", nil, nil, nil)
	}()

	req, err := http.NewRequestWithContext(ctx, "GET", "http://docker/containers/"+created.ID+"/archive?path="+url.QueryEscape("/data/."), nil)
	if err != nil {
		return 0, err
	}
	res, err := r.docker.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode >= 400 {
		return 0, model.Err("VOLUME_UNAVAILABLE", fmt.Sprintf("Docker volume archive failed (%d)", res.StatusCode))
	}
	cw := &volCountingWriter{w: dst}
	if _, err := io.Copy(cw, res.Body); err != nil {
		return 0, err
	}
	return cw.n, nil
}

// restoreVolumeViaContainer pre-validates the archive and performs a stage-and-swap restore
// inside an isolated NetworkMode=none Docker helper container so failures never wipe existing data.
func (r *Runtime) restoreVolumeViaContainer(ctx context.Context, app, volName string, src io.Reader, size int64) error {
	if seeker, ok := src.(io.ReadSeeker); ok {
		if err := ValidateVolumeTar(seeker); err != nil {
			return err
		}
		if _, err := seeker.Seek(0, io.SeekStart); err != nil {
			return err
		}
	}
	if err := r.pullMember(ctx, volumeBackupHelperImage); err != nil {
		return err
	}
	stageName := ".hostlier-restore-stage-" + randomHex8()
	prevName := ".hostlier-restore-prev-" + randomHex8()
	body := map[string]any{
		"Image":           volumeBackupHelperImage,
		"Cmd":             []string{"sh", "-ec", "mkdir -p /data/" + stageName + " && exec sleep 3600"},
		"NetworkDisabled": true,
		"Labels":          r.labels(app),
		"HostConfig": map[string]any{
			"NetworkMode":    "none",
			"ReadonlyRootfs": true,
			"SecurityOpt":    []string{"no-new-privileges:true"},
			"CapDrop":        []string{"ALL"},
			"CapAdd":         []string{"CHOWN", "DAC_OVERRIDE", "FOWNER"},
			"Binds":          []string{volName + ":/data"},
		},
	}
	var created struct {
		ID string `json:"Id"`
	}
	if err := r.api(ctx, "POST", "/containers/create", body, &created, nil); err != nil {
		return err
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = r.api(cctx, "DELETE", "/containers/"+created.ID+"?force=true", nil, nil, nil)
	}()
	if err := r.api(ctx, "POST", "/containers/"+created.ID+"/start", nil, nil, nil); err != nil {
		return err
	}
	// Ensure staging directory exists before streaming archive into it.
	if err := r.dockerExecHelper(ctx, created.ID, []string{"mkdir", "-p", "/data/" + stageName}); err != nil {
		return err
	}
	putReq, err := http.NewRequestWithContext(ctx, "PUT", "http://docker/containers/"+created.ID+"/archive?path="+url.QueryEscape("/data/"+stageName), src)
	if err != nil {
		return err
	}
	putReq.ContentLength = size
	putReq.Header.Set("Content-Type", "application/x-tar")
	res, err := r.docker.Do(putReq)
	if err != nil {
		_ = r.dockerExecHelper(context.Background(), created.ID, []string{"rm", "-rf", "/data/" + stageName})
		return err
	}
	_, _ = io.Copy(io.Discard, res.Body)
	res.Body.Close()
	if res.StatusCode >= 400 {
		_ = r.dockerExecHelper(context.Background(), created.ID, []string{"rm", "-rf", "/data/" + stageName})
		return model.Err("VOLUME_ARCHIVE", fmt.Sprintf("Docker volume restore extraction failed (%d)", res.StatusCode))
	}

	swapScript := fmt.Sprintf(`set -e
stage="/data/%s"
prev="/data/%s"
mkdir -p "$prev"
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
  rm -rf "$stage" "$prev"
  exit 1
fi
rm -rf "$prev" "$stage"
`, stageName, prevName)
	return r.dockerExecHelper(ctx, created.ID, []string{"sh", "-ec", swapScript})
}

func (r *Runtime) dockerExecHelper(ctx context.Context, containerID string, cmd []string) error {
	var created struct {
		ID string `json:"Id"`
	}
	if err := r.api(ctx, "POST", "/containers/"+containerID+"/exec", map[string]any{
		"Cmd":          cmd,
		"AttachStdout": false,
		"AttachStderr": false,
	}, &created, nil); err != nil {
		return err
	}
	if err := r.api(ctx, "POST", "/exec/"+created.ID+"/start", map[string]any{"Detach": false, "Tty": false}, nil, nil); err != nil {
		return err
	}
	var inspected struct {
		ExitCode int `json:"ExitCode"`
	}
	if err := r.api(ctx, "GET", "/exec/"+created.ID+"/json", nil, &inspected, nil); err != nil {
		return err
	}
	if inspected.ExitCode != 0 {
		return model.Err("VOLUME_ARCHIVE", "Docker volume restore swap failed")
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

func metadataLabels(obj map[string]any) map[string]string {
	out := map[string]string{}
	meta, _ := obj["metadata"].(map[string]any)
	raw, _ := meta["labels"].(map[string]any)
	for k, v := range raw {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

type inodeKey struct {
	dev uint64
	ino uint64
}

// archiveDirectoryToTar streams a validated PAX tar archive of root into dst, preserving
// UID/GID, full mode bits (including setuid/setgid/sticky), mtimes, directories, regular files,
// hardlinks, and volume-confined symlinks.
func archiveDirectoryToTar(ctx context.Context, root string, dst io.Writer) (int64, error) {
	volRoot, err := os.OpenRoot(root)
	if err != nil {
		return 0, err
	}
	defer volRoot.Close()

	cw := &volCountingWriter{w: dst}
	tw := tar.NewWriter(cw)
	seenInodes := map[inodeKey]string{}

	err = filepath.Walk(root, func(fpath string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, err := filepath.Rel(root, fpath)
		if err != nil || rel == "." {
			return err
		}
		slashRel := filepath.ToSlash(rel)
		linkTarget := ""
		var regFile *os.File
		if info.Mode()&os.ModeSymlink != 0 {
			linkTarget, err = volRoot.Readlink(rel)
			if err != nil {
				return err
			}
			if filepath.IsAbs(linkTarget) || strings.HasPrefix(path.Clean(path.Join(path.Dir(slashRel), linkTarget)), "..") {
				return model.Err("VOLUME_UNSAFE_LINK", "Volume contains symlink escaping its root")
			}
		} else if info.Mode().IsRegular() {
			// Open through os.Root with O_NOFOLLOW to prevent symlink-swap host file reads on live volumes.
			f, err := volRoot.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
			if err != nil {
				return err
			}
			st, statErr := f.Stat()
			if statErr != nil || !st.Mode().IsRegular() {
				f.Close()
				if statErr != nil {
					return statErr
				}
				return model.Err("VOLUME_UNSAFE_LINK", "Volume file changed to non-regular file during backup")
			}
			info = st
			regFile = f
		} else if !info.IsDir() {
			return nil
		}
		if regFile != nil {
			defer regFile.Close()
		}
		hdr, err := tar.FileInfoHeader(info, linkTarget)
		if err != nil {
			return err
		}
		hdr.Format = tar.FormatPAX
		hdr.Name = slashRel

		isHardlink := false
		if info.Mode().IsRegular() {
			if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Nlink > 1 {
				key := inodeKey{dev: uint64(st.Dev), ino: uint64(st.Ino)}
				if first, exists := seenInodes[key]; exists {
					hdr.Typeflag = tar.TypeLink
					hdr.Linkname = first
					hdr.Size = 0
					isHardlink = true
				} else {
					seenInodes[key] = slashRel
				}
			}
		}
		if err = tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.Mode().IsRegular() && !isHardlink {
			if _, copyErr := io.CopyN(tw, regFile, hdr.Size); copyErr != nil {
				return copyErr
			}
		}
		return nil
	})
	if err != nil {
		tw.Close()
		return 0, err
	}
	if err = tw.Close(); err != nil {
		return 0, err
	}
	return cw.n, nil
}

type dirMeta struct {
	rel   string
	mode  os.FileMode
	uid   int
	gid   int
	mtime time.Time
}

// extractTarToDirectory atomically stage-and-swaps a validated tar stream into root, preserving
// UID/GID (when root), full POSIX mode bits (setuid/setgid/sticky), hardlinks, symlinks, and mtimes.
// Corrupt or truncated archives leave existing volume contents completely untouched.
func extractTarToDirectory(ctx context.Context, root string, src io.Reader) error {
	cleanRoot := filepath.Clean(root)
	stageName := ".hostlier-restore-stage-" + randomHex8()
	stageDir := filepath.Join(cleanRoot, stageName)
	if err := os.Mkdir(stageDir, 0700); err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(stageDir) }()

	stageRoot, err := os.OpenRoot(stageDir)
	if err != nil {
		return err
	}
	defer stageRoot.Close()

	isRoot := os.Geteuid() == 0
	tr := tar.NewReader(src)
	var dirs []dirMeta
	symlinks := map[string]string{}

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return model.Err("VOLUME_ARCHIVE", "Corrupt volume backup archive")
		}
		clean, ok := safeTarRelPath(hdr.Name)
		if !ok {
			return model.Err("VOLUME_ARCHIVE", "Unsafe path in volume backup archive")
		}
		if clean == "." {
			continue
		}
		if hasSymlinkParent(clean, symlinks) {
			return model.Err("VOLUME_ARCHIVE", "Path traverses symlink in volume backup archive")
		}
		rel := filepath.FromSlash(clean)
		parent := filepath.Dir(rel)
		mode := tarFileMode(hdr.Mode)

		switch hdr.Typeflag {
		case tar.TypeXHeader, tar.TypeXGlobalHeader, tar.TypeGNULongName, tar.TypeGNULongLink:
			continue
		case tar.TypeDir:
			if err = stageRoot.MkdirAll(rel, 0755); err != nil {
				return err
			}
			dirs = append(dirs, dirMeta{rel: rel, mode: mode, uid: hdr.Uid, gid: hdr.Gid, mtime: hdr.ModTime})
		case tar.TypeReg, tar.TypeRegA, tar.TypeGNUSparse:
			if parent != "." {
				if err = stageRoot.MkdirAll(parent, 0755); err != nil {
					return err
				}
			}
			f, err := stageRoot.OpenFile(rel, os.O_CREATE|os.O_TRUNC|os.O_WRONLY|syscall.O_NOFOLLOW, mode&0777)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(f, tr)
			if copyErr == nil {
				copyErr = f.Sync()
			}
			closeErr := f.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
			if isRoot {
				_ = stageRoot.Lchown(rel, hdr.Uid, hdr.Gid)
			}
			// Apply full mode bits (including setuid/setgid/sticky) AFTER chown.
			if err = stageRoot.Chmod(rel, mode); err != nil {
				return err
			}
			if !hdr.ModTime.IsZero() {
				_ = stageRoot.Chtimes(rel, hdr.ModTime, hdr.ModTime)
			}
		case tar.TypeSymlink:
			if hdr.Linkname == "" || path.IsAbs(hdr.Linkname) || strings.Contains(hdr.Linkname, "\\") {
				return model.Err("VOLUME_ARCHIVE", "Unsafe symlink in volume backup archive")
			}
			resolved := path.Clean(path.Join(path.Dir(clean), hdr.Linkname))
			if resolved == ".." || strings.HasPrefix(resolved, "../") || path.IsAbs(resolved) {
				return model.Err("VOLUME_ARCHIVE", "Unsafe symlink in volume backup archive")
			}
			symlinks[clean] = hdr.Linkname
			if parent != "." {
				if err = stageRoot.MkdirAll(parent, 0755); err != nil {
					return err
				}
			}
			if err = stageRoot.Symlink(filepath.FromSlash(hdr.Linkname), rel); err != nil {
				return err
			}
			if isRoot {
				_ = stageRoot.Lchown(rel, hdr.Uid, hdr.Gid)
			}
		case tar.TypeLink:
			linkClean, linkOK := safeTarRelPath(hdr.Linkname)
			if !linkOK || linkClean == "." || hasSymlinkParent(linkClean, symlinks) {
				return model.Err("VOLUME_ARCHIVE", "Unsafe hardlink in volume backup archive")
			}
			if parent != "." {
				if err = stageRoot.MkdirAll(parent, 0755); err != nil {
					return err
				}
			}
			if err = stageRoot.Link(filepath.FromSlash(linkClean), rel); err != nil {
				return err
			}
		default:
			return model.Err("VOLUME_ARCHIVE", "Unsupported special file in volume backup archive")
		}
	}

	for entry, target := range symlinks {
		if !resolveTarSymlinkTarget(entry, target, symlinks) {
			return model.Err("VOLUME_ARCHIVE", "Symlink escapes volume root")
		}
	}

	// Apply directory ownership, full modes, and mtimes bottom-up so child writes don't clobber parent mtime.
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i].rel) > len(dirs[j].rel) })
	for _, d := range dirs {
		if isRoot {
			_ = stageRoot.Lchown(d.rel, d.uid, d.gid)
		}
		if err := stageRoot.Chmod(d.rel, d.mode); err != nil {
			return err
		}
		if !d.mtime.IsZero() {
			_ = stageRoot.Chtimes(d.rel, d.mtime, d.mtime)
		}
	}
	_ = stageRoot.Close()

	// Stage-and-swap: move existing contents aside into prevDir before moving staged contents into root.
	prevName := ".hostlier-restore-prev-" + randomHex8()
	prevDir := filepath.Join(cleanRoot, prevName)
	if err := os.Mkdir(prevDir, 0700); err != nil {
		return err
	}

	existingEntries, err := os.ReadDir(cleanRoot)
	if err != nil {
		_ = os.RemoveAll(prevDir)
		return err
	}
	var movedPrev []string
	rollbackPrev := func() {
		for _, name := range movedPrev {
			_ = os.Rename(filepath.Join(prevDir, name), filepath.Join(cleanRoot, name))
		}
		_ = os.RemoveAll(prevDir)
	}
	for _, entry := range existingEntries {
		name := entry.Name()
		if name == stageName || name == prevName {
			continue
		}
		if err := os.Rename(filepath.Join(cleanRoot, name), filepath.Join(prevDir, name)); err != nil {
			rollbackPrev()
			return err
		}
		movedPrev = append(movedPrev, name)
	}

	stagedEntries, err := os.ReadDir(stageDir)
	if err != nil {
		rollbackPrev()
		return err
	}
	var movedNew []string
	for _, entry := range stagedEntries {
		name := entry.Name()
		if err := os.Rename(filepath.Join(stageDir, name), filepath.Join(cleanRoot, name)); err != nil {
			for _, n := range movedNew {
				_ = os.RemoveAll(filepath.Join(cleanRoot, n))
			}
			rollbackPrev()
			return err
		}
		movedNew = append(movedNew, name)
	}

	_ = os.RemoveAll(prevDir)
	return nil
}
