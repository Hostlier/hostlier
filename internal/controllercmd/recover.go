package controllercmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"hostlier/internal/controller"
	"hostlier/internal/recovery"
	"hostlier/internal/store"
)

// recoveryPlanReport summarizes verified controller recovery inputs, installed assets,
// and exact next-step restore commands for databases, volumes, and applications.
type recoveryPlanReport struct {
	Mode              string                  `json:"mode"`
	DryRun            bool                    `json:"dryRun"`
	SourceStateDir    string                  `json:"sourceStateDir"`
	TargetStateDir    string                  `json:"targetStateDir"`
	ExactPathMatch    bool                    `json:"exactPathMatch"`
	ObjectID          string                  `json:"objectId,omitempty"`
	InstalledConfig   bool                    `json:"installedConfig"`
	StagedConfigFiles []string                `json:"stagedConfigFiles,omitempty"`
	StagedCaddyFiles  []string                `json:"stagedCaddyFiles,omitempty"`
	Databases         []recoveryResourceEntry `json:"databases,omitempty"`
	Volumes           []recoveryVolumeEntry   `json:"volumes,omitempty"`
	Applications      []string                `json:"applications,omitempty"`
	NextSteps         []string                `json:"nextSteps,omitempty"`
}

type recoveryResourceEntry struct {
	Name           string `json:"name"`
	Type           string `json:"type"`
	Storage        string `json:"storage"`
	LatestBackupID string `json:"latestBackupId,omitempty"`
	LatestS3Object string `json:"latestS3Object,omitempty"`
	RestoreCommand string `json:"restoreCommand,omitempty"`
}

type recoveryVolumeEntry struct {
	Application    string `json:"application"`
	Volume         string `json:"volume"`
	LatestBackupID string `json:"latestBackupId,omitempty"`
	RestoreCommand string `json:"restoreCommand,omitempty"`
}

// runControllerRecover orchestrates single-command replacement-VPS disaster recovery
// from either a local controller archive (--input) or an encrypted S3 object (--from-s3).
func (s *session) runControllerRecover() error {
	dir := defaultValue(s.flags["state-dir"], "/var/lib/hostlier")
	dryRun := s.flags["dry-run"] == "true"
	installConfig := s.flags["install-config"] == "true"
	if !dryRun && s.flags["source-stopped"] != "true" {
		return fmt.Errorf("recover requires --source-stopped (or use --dry-run to preview)")
	}
	if _, statErr := os.Lstat(dir); !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("destination --state-dir %s already exists; replacement VPS recovery requires an absent state directory", dir)
	}
	tarPath, objectID, cleanup, err := s.resolveRecoveryArchive(s.ctx, dir, dryRun)
	if err != nil {
		return err
	}
	if cleanup != nil {
		defer cleanup()
	}

	manifest, err := store.InspectExport(tarPath)
	if err != nil {
		return fmt.Errorf("backup archive verification failed: %w", err)
	}

	report := recoveryPlanReport{
		Mode:           "local-archive",
		DryRun:         dryRun,
		SourceStateDir: manifest.StateDirectory,
		TargetStateDir: dir,
		ExactPathMatch: filepath.Clean(manifest.StateDirectory) == filepath.Clean(dir),
		ObjectID:       objectID,
	}
	if objectID != "" {
		report.Mode = "s3-offsite"
	}
	for name := range manifest.Files {
		if strings.HasPrefix(name, "recovery-config/etc/hostlier/") {
			report.StagedConfigFiles = append(report.StagedConfigFiles, strings.TrimPrefix(name, "recovery-config/"))
		}
		if strings.HasPrefix(name, "recovery-config/var/lib/caddy/") {
			report.StagedCaddyFiles = append(report.StagedCaddyFiles, strings.TrimPrefix(name, "recovery-config/"))
		}
	}
	sort.Strings(report.StagedConfigFiles)
	sort.Strings(report.StagedCaddyFiles)

	if dryRun {
		report.NextSteps = []string{
			"Re-run without --dry-run and with --source-stopped (and optionally --install-config) to execute the recovery.",
		}
		return s.print(report)
	}

	if err = store.Restore(tarPath, dir); err != nil {
		return err
	}
	if installConfig {
		settingsRoot := defaultValue(s.flags["settings-root"], "/etc/hostlier")
		caddyRoot := defaultValue(s.flags["caddy-root"], "/var/lib/caddy")
		if err = installStagedTree(filepath.Join(dir, "recovery-config", "etc", "hostlier"), settingsRoot, true, ""); err != nil {
			return fmt.Errorf("reinstalling staged controller settings failed: %w", err)
		}
		if err = installStagedTree(filepath.Join(dir, "recovery-config", "var", "lib", "caddy"), caddyRoot, false, "caddy"); err != nil {
			return fmt.Errorf("reinstalling staged Caddy state failed: %w", err)
		}
		report.InstalledConfig = true
	}

	if err = populateRestoredInventory(dir, &report); err != nil {
		return err
	}
	if !report.InstalledConfig && (len(report.StagedConfigFiles) > 0 || len(report.StagedCaddyFiles) > 0) {
		report.NextSteps = append(report.NextSteps, "Review and reinstall staged configuration under "+filepath.Join(dir, "recovery-config")+" (or re-run with --install-config).")
	}
	if !report.ExactPathMatch {
		report.NextSteps = append(report.NextSteps, "Warning: target --state-dir differs from original "+report.SourceStateDir+"; runtime activation is fenced until restored to the original absolute path.")
	}
	report.NextSteps = append(report.NextSteps, "Start hostlier.service (and edge proxy), then run any listed database/volume restore commands and redeploy applications.")
	return s.print(report)
}

// selectLatestControllerObject picks the genuinely newest offsite controller backup by S3 LastModified
// timestamp and authenticated envelope CreatedAt, never lexicographical ordering of random hex IDs.
func selectLatestControllerObject(ctx context.Context, typed recovery.TypedObjects, key []byte) (string, error) {
	var candidates []recovery.TypedObjectInfo
	if lister, ok := typed.(recovery.TypedObjectLister); ok {
		items, err := lister.ListTypedInfo(ctx, "controller", ".hcb")
		if err != nil {
			return "", err
		}
		candidates = items
	} else {
		keys, err := typed.ListTyped(ctx, "controller", ".hcb")
		if err != nil {
			return "", err
		}
		candidates = make([]recovery.TypedObjectInfo, 0, len(keys))
		for _, k := range keys {
			candidates = append(candidates, recovery.TypedObjectInfo{Key: k})
		}
	}
	if len(candidates) == 0 {
		return "", errors.New("no offsite controller backups found")
	}
	// Check whether S3 returned meaningful LastModified timestamps.
	hasTimestamps := false
	for _, c := range candidates {
		if c.LastModified > 0 {
			hasTimestamps = true
			break
		}
	}
	if hasTimestamps {
		sort.Slice(candidates, func(i, j int) bool {
			if candidates[i].LastModified != candidates[j].LastModified {
				return candidates[i].LastModified > candidates[j].LastModified
			}
			return candidates[i].Key > candidates[j].Key
		})
		// Disambiguate any ties within the top timestamp window using authenticated envelope CreatedAt.
		topMod := candidates[0].LastModified
		var tied []recovery.TypedObjectInfo
		for _, c := range candidates {
			if c.LastModified == topMod || topMod-c.LastModified <= 1000 {
				tied = append(tied, c)
			}
		}
		if len(tied) == 1 {
			return tied[0].Key, nil
		}
		candidates = tied
	}
	// Authenticate envelope headers (only a few hundred bytes each) to pick the highest CreatedAt.
	bestKey := ""
	var bestCreated int64 = -1
	for _, c := range candidates {
		rc, err := typed.GetTypedStream(ctx, "controller", ".hcb", c.Key)
		if err != nil {
			continue
		}
		meta, peekErr := recovery.PeekControllerMeta(key, rc)
		_ = rc.Close()
		if peekErr != nil || meta.ID != c.Key {
			continue
		}
		if bestKey == "" || meta.CreatedAt > bestCreated {
			bestKey = c.Key
			bestCreated = meta.CreatedAt
		}
	}
	if bestKey == "" {
		return "", errors.New("no valid authenticated offsite controller backup found")
	}
	return bestKey, nil
}

// privateRecoveryStageFile creates a 0600 file inside a private 0700 staging directory located next to
// the target state directory so decrypted secret material (secret.key, state.db) never lands in /tmp.
func privateRecoveryStageFile(targetStateDir string, dryRun bool) (*os.File, string, func(), error) {
	parent := filepath.Dir(filepath.Clean(targetStateDir))
	stageParent := ""
	if info, err := os.Stat(parent); err == nil && info.IsDir() {
		stageParent = parent
	} else if !dryRun {
		if err := os.MkdirAll(parent, 0700); err != nil {
			return nil, "", nil, err
		}
		stageParent = parent
	}
	stageDir, err := os.MkdirTemp(stageParent, ".hostlier-recover-*")
	if err != nil {
		return nil, "", nil, err
	}
	if err = os.Chmod(stageDir, 0700); err != nil {
		_ = os.RemoveAll(stageDir)
		return nil, "", nil, err
	}
	path := filepath.Join(stageDir, "controller.tar")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		_ = os.RemoveAll(stageDir)
		return nil, "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(stageDir) }
	return f, path, cleanup, nil
}

func (s *session) resolveRecoveryArchive(ctx context.Context, targetStateDir string, dryRun bool) (path, objectID string, cleanup func(), err error) {
	input := s.flags["input"]
	fromS3 := s.flags["from-s3"]
	if input != "" && fromS3 != "" {
		return "", "", nil, fmt.Errorf("choose either --input FILE or --from-s3 OBJECT_ID, not both")
	}
	if input != "" {
		return input, "", nil, nil
	}
	if fromS3 == "" {
		return "", "", nil, fmt.Errorf("recover requires --input FILE or --from-s3 OBJECT_ID")
	}
	destID := s.flags["destination"]
	if destID == "" {
		return "", "", nil, fmt.Errorf("--from-s3 requires --destination ID and --data-config FILE")
	}
	destinations, err := s.loadRecoveryDestinations()
	if err != nil {
		return "", "", nil, err
	}
	dest := destinations[destID]
	if dest == nil {
		return "", "", nil, fmt.Errorf("recovery destination %q not found in --data-config", destID)
	}
	typed, ok := dest.Objects.(recovery.TypedObjects)
	if !ok {
		return "", "", nil, fmt.Errorf("recovery destination %q does not support controller object storage", destID)
	}
	if fromS3 == "latest" {
		latest, selErr := selectLatestControllerObject(ctx, typed, dest.Key)
		if selErr != nil {
			return "", "", nil, fmt.Errorf("no offsite controller backups found under destination %q: %w", destID, selErr)
		}
		fromS3 = latest
	}
	rc, err := typed.GetTypedStream(ctx, "controller", ".hcb", fromS3)
	if err != nil {
		return "", "", nil, fmt.Errorf("failed to download controller backup %s: %w", fromS3, err)
	}
	defer rc.Close()
	tmp, tmpPath, stageCleanup, err := privateRecoveryStageFile(targetStateDir, dryRun)
	if err != nil {
		return "", "", nil, err
	}
	meta, openErr := recovery.OpenControllerStream(dest.Key, rc, tmp)
	if openErr == nil {
		openErr = tmp.Sync()
	}
	closeErr := tmp.Close()
	if openErr != nil || closeErr != nil || meta.ID != fromS3 {
		stageCleanup()
		return "", "", nil, fmt.Errorf("controller backup authentication failed for %s: %v", fromS3, openErr)
	}
	return tmpPath, fromS3, stageCleanup, nil
}

func lookupChownIDs(ownerName string) (uid, gid int, ok bool) {
	if ownerName == "" || os.Geteuid() != 0 {
		return -1, -1, false
	}
	u, err := user.Lookup(ownerName)
	if err != nil {
		return -1, -1, false
	}
	g, err := user.LookupGroup(ownerName)
	if err != nil {
		return -1, -1, false
	}
	uidVal, err1 := strconv.Atoi(u.Uid)
	gidVal, err2 := strconv.Atoi(g.Gid)
	if err1 != nil || err2 != nil {
		return -1, -1, false
	}
	return uidVal, gidVal, true
}

func installStagedTree(srcRoot, dstRoot string, allowLinks bool, ownerName string) error {
	info, err := os.Lstat(srcRoot)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("unsafe staged source directory: %v", err)
	}
	absDst, err := filepath.Abs(filepath.Clean(dstRoot))
	if err != nil {
		return err
	}
	if dstInfo, statErr := os.Lstat(absDst); statErr == nil {
		if !dstInfo.IsDir() || dstInfo.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("unsafe destination directory: %s", absDst)
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}
	if err = os.MkdirAll(absDst, 0700); err != nil {
		return err
	}
	uid, gid, doChown := lookupChownIDs(ownerName)
	if doChown {
		_ = os.Chown(absDst, uid, gid)
	}
	prefix := absDst + string(os.PathSeparator)

	return filepath.Walk(srcRoot, func(path string, fi os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcRoot, path)
		if err != nil || rel == "." {
			return err
		}
		target := filepath.Clean(filepath.Join(absDst, rel))
		if !strings.HasPrefix(target, prefix) {
			return fmt.Errorf("staged path escapes destination root: %s", rel)
		}
		if fi.IsDir() {
			if err := os.MkdirAll(target, 0700); err != nil {
				return err
			}
			if doChown {
				_ = os.Chown(target, uid, gid)
			}
			return nil
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			if !allowLinks {
				return fmt.Errorf("symlinks are not permitted in %s: %s", absDst, rel)
			}
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if filepath.IsAbs(link) {
				return fmt.Errorf("absolute symlink rejected in staged config: %s -> %s", rel, link)
			}
			resolved := filepath.Clean(filepath.Join(filepath.Dir(target), link))
			if !strings.HasPrefix(resolved, prefix) {
				return fmt.Errorf("symlink escapes destination root: %s -> %s", rel, link)
			}
			if err = os.MkdirAll(filepath.Dir(target), 0700); err != nil {
				return err
			}
			_ = os.Remove(target)
			if err = os.Symlink(link, target); err != nil {
				return err
			}
			if doChown {
				_ = os.Lchown(target, uid, gid)
			}
			return nil
		}
		if !fi.Mode().IsRegular() {
			return nil
		}
		if err = os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		// Never follow an existing symlink at the destination path.
		if existing, statErr := os.Lstat(target); statErr == nil {
			if existing.Mode()&os.ModeSymlink != 0 || existing.IsDir() {
				if err := os.Remove(target); err != nil {
					return err
				}
			}
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, in)
		if copyErr == nil {
			copyErr = out.Sync()
		}
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		if doChown {
			_ = os.Chown(target, uid, gid)
		}
		return nil
	})
}

func populateRestoredInventory(dir string, report *recoveryPlanReport) error {
	var state controller.State
	s, err := store.Open(dir, &state)
	if err != nil {
		return err
	}
	defer s.Close()

	for name, app := range state.Applications {
		if app == nil || app.Status == "deleted" {
			continue
		}
		report.Applications = append(report.Applications, name)
		for volName := range app.Spec.Volumes {
			entry := recoveryVolumeEntry{Application: name, Volume: volName}
			var bestAt int64
			for id, vb := range state.VolumeBackups {
				if vb.Application == name && vb.Volume == volName && vb.CreatedAt >= bestAt {
					bestAt = vb.CreatedAt
					entry.LatestBackupID = id
				}
			}
			if entry.LatestBackupID != "" {
				entry.RestoreCommand = fmt.Sprintf("hostlier backup volume-restore %s --app %s --volume %s", entry.LatestBackupID, name, volName)
			}
			report.Volumes = append(report.Volumes, entry)
		}
	}
	sort.Strings(report.Applications)

	for name, res := range state.Resources {
		if res == nil || res.Status == "deleted" {
			continue
		}
		entry := recoveryResourceEntry{Name: name, Type: res.Type, Storage: res.Spec.Storage}
		var bestLocal int64
		for id, b := range state.Backups {
			if b.Name == name && b.CreatedAt >= bestLocal {
				bestLocal = b.CreatedAt
				entry.LatestBackupID = id
			}
		}
		var bestRemote int64
		for key, pt := range state.RecoveryPoints {
			if pt.Verified && pt.Source == name && pt.CreatedAt >= bestRemote {
				bestRemote = pt.CreatedAt
				entry.LatestS3Object = key
			}
		}
		if entry.LatestBackupID != "" {
			entry.RestoreCommand = fmt.Sprintf("hostlier resource restore %s %s-restored --storage %s --backup %s", res.Type, name, res.Spec.Storage, entry.LatestBackupID)
		} else if entry.LatestS3Object != "" {
			entry.RestoreCommand = fmt.Sprintf("hostlier backup import %s --destination <DEST> && hostlier resource restore %s %s-restored --storage %s --backup <LOCAL_ID>", entry.LatestS3Object, res.Type, name, res.Spec.Storage)
		}
		report.Databases = append(report.Databases, entry)
	}
	sort.Slice(report.Databases, func(i, j int) bool { return report.Databases[i].Name < report.Databases[j].Name })
	sort.Slice(report.Volumes, func(i, j int) bool {
		if report.Volumes[i].Application == report.Volumes[j].Application {
			return report.Volumes[i].Volume < report.Volumes[j].Volume
		}
		return report.Volumes[i].Application < report.Volumes[j].Application
	})
	return nil
}
