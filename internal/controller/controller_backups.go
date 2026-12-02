package controller

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"sort"

	"hostlier/internal/model"
	"hostlier/internal/recovery"
	"hostlier/internal/store"
)

const controllerBackupResource = "@controller"

func (c *Controller) queueControllerBackup(policy *BackupPolicy) (any, error) {
	if !c.backupPolicyLive(policy) {
		return nil, model.Err("RECOVERY_POLICY", "Policy authority expired or destination changed")
	}
	for _, existing := range c.state.RecoveryJobs {
		if existing.Kind == "controller-backup" && (existing.Status == "queued" || existing.Status == "running") {
			return nil, model.Err("RESOURCE_BUSY", "A controller backup job is already in progress")
		}
	}
	id := random()
	job := &RecoveryJob{
		ID:                     id,
		Kind:                   "controller-backup",
		Status:                 "queued",
		Phase:                  "accepted",
		Source:                 controllerBackupResource,
		Destination:            policy.Destination,
		DestinationFingerprint: policy.DestinationFingerprint,
		Policy:                 policy.Name,
		CreatedAt:              c.opts.Now().UnixMilli(),
	}
	return c.acceptRecoveryJob(job)
}

// runControllerOffsiteBackup performs a zero-downtime live SQLite WAL metadata export,
// encrypts it with the independent S3 recovery key (HOSTLIER-CTRL-S3-v1), uploads it
// immutably, verifies read-back decryption, and prunes older verified copies.
func (c *Controller) runControllerOffsiteBackup(ctx context.Context, job *RecoveryJob) error {
	if !c.recoveryPolicyEnabled(job.Policy) {
		return model.Err("RECOVERY_POLICY", "Scheduled authority was disabled or revoked before execution")
	}
	d, err := c.recoveryDestination(job.Destination, job.DestinationFingerprint)
	if err != nil {
		return err
	}
	if err = c.updateRecoveryPhase(job.ID, "controller-snapshot"); err != nil {
		return err
	}

	tarFile, tarPath, tarCleanup, err := c.newBackupSpoolFile("controller-meta-*.tar")
	if err != nil {
		return err
	}
	tarFile.Close()
	_ = os.Remove(tarPath) // FinalizeExport uses O_CREATE|O_EXCL
	defer tarCleanup()

	c.mu.Lock()
	files, capErr := c.store.CaptureExport(c.opts.ConfigPath)
	hostname := c.state.Hostname
	stateDir := c.store.Dir()
	c.mu.Unlock()
	if capErr != nil {
		return capErr
	}
	if err = store.FinalizeExport(tarPath, files, "/etc/hostlier", "/var/lib/caddy"); err != nil {
		return err
	}
	tarDigest, tarSize, err := fileSHA256(tarPath)
	if err != nil {
		return err
	}

	sealedFile, sealedPath, sealedCleanup, err := c.newBackupSpoolFile("controller-s3-*.hcb")
	if err != nil {
		return err
	}
	defer sealedCleanup()

	meta := recovery.ControllerBundleMeta{
		Version:        1,
		ID:             job.ID,
		Hostname:       hostname,
		StateDirectory: stateDir,
		CreatedAt:      job.CreatedAt,
		SHA256:         tarDigest,
		Size:           tarSize,
	}
	srcTar, err := os.Open(tarPath)
	if err != nil {
		sealedFile.Close()
		return err
	}
	sealErr := recovery.SealControllerStream(d.Key, meta, srcTar, sealedFile)
	srcTar.Close()
	if sealErr == nil {
		sealErr = sealedFile.Sync()
	}
	closeErr := sealedFile.Close()
	if sealErr != nil {
		return sealErr
	}
	if closeErr != nil {
		return closeErr
	}
	sealedDigest, sealedSize, err := fileSHA256(sealedPath)
	if err != nil {
		return err
	}

	if err = c.updateRecoveryPhase(job.ID, "s3-upload"); err != nil {
		return err
	}
	if err = putTypedRecoveryFile(ctx, d, "controller", ".hcb", job.ID, sealedPath, sealedSize); err != nil {
		return err
	}

	if err = c.updateRecoveryPhase(job.ID, "s3-readback"); err != nil {
		return err
	}
	restored, receivedDigest, err := openControllerRecoveryStream(ctx, d, job.ID, io.Discard)
	if err != nil || restored.ID != job.ID || restored.SHA256 != tarDigest || receivedDigest != sealedDigest {
		return errors.New("S3 controller backup read-back verification failed")
	}

	c.mu.Lock()
	retained := c.state.RecoveryJobs[job.ID]
	retained.ObjectKey = job.ID
	c.state.RecoveryPoints[job.ID] = RemoteRecoveryPoint{
		Key:                    job.ID,
		Policy:                 job.Policy,
		Source:                 controllerBackupResource,
		Destination:            job.Destination,
		DestinationFingerprint: job.DestinationFingerprint,
		CreatedAt:              job.CreatedAt,
		Verified:               true,
	}
	saveErr := c.store.Save(c.state)
	c.mu.Unlock()
	if saveErr != nil {
		return saveErr
	}
	return c.retainControllerRecovery(ctx, job, d)
}

func (c *Controller) retainControllerRecovery(ctx context.Context, job *RecoveryJob, d *recovery.Destination) error {
	if err := c.updateRecoveryPhase(job.ID, "retention"); err != nil {
		return err
	}
	c.mu.Lock()
	policy := c.state.BackupPolicies[job.Policy]
	keep := 1
	if policy != nil && policy.Retain >= 1 {
		keep = policy.Retain
	}
	var points []RemoteRecoveryPoint
	for _, pt := range c.state.RecoveryPoints {
		if pt.Verified && pt.Policy == job.Policy && pt.DestinationFingerprint == job.DestinationFingerprint && pt.Source == controllerBackupResource {
			points = append(points, pt)
		}
	}
	c.mu.Unlock()
	if len(points) <= keep {
		return nil
	}
	sort.Slice(points, func(i, j int) bool {
		if points[i].CreatedAt == points[j].CreatedAt {
			return points[i].Key > points[j].Key
		}
		return points[i].CreatedAt > points[j].CreatedAt
	})
	checked, _, err := openControllerRecoveryStream(ctx, d, points[0].Key, io.Discard)
	if err != nil || checked.ID != points[0].Key {
		return errors.New("controller retention survivor unavailable")
	}
	for _, pt := range points[keep:] {
		if err = deleteTypedRecoveryObject(ctx, d, "controller", ".hcb", pt.Key); err != nil {
			return err
		}
		c.mu.Lock()
		delete(c.state.RecoveryPoints, pt.Key)
		saveErr := c.store.Save(c.state)
		c.mu.Unlock()
		if saveErr != nil {
			return saveErr
		}
	}
	return nil
}

func putTypedRecoveryFile(ctx context.Context, d *recovery.Destination, namespace, ext, key, filePath string, size int64) error {
	if typed, ok := d.Objects.(recovery.TypedObjects); ok {
		f, err := os.Open(filePath)
		if err != nil {
			return err
		}
		defer f.Close()
		return typed.PutTypedStream(ctx, namespace, ext, key, f, size)
	}
	return putRecoveryFile(ctx, d, key, filePath, size)
}

func openControllerRecoveryStream(ctx context.Context, d *recovery.Destination, key string, dst io.Writer) (recovery.ControllerBundleMeta, string, error) {
	rc, err := getTypedRecoveryStream(ctx, d, "controller", ".hcb", key)
	if err != nil {
		return recovery.ControllerBundleMeta{}, "", err
	}
	defer rc.Close()
	hasher := sha256.New()
	meta, err := recovery.OpenControllerStream(d.Key, io.TeeReader(rc, hasher), dst)
	if err != nil {
		return recovery.ControllerBundleMeta{}, "", err
	}
	if n, drainErr := io.Copy(io.Discard, io.TeeReader(rc, hasher)); drainErr != nil || n > 0 {
		return recovery.ControllerBundleMeta{}, "", errors.New("unexpected trailing bytes in controller recovery object")
	}
	return meta, hex.EncodeToString(hasher.Sum(nil)), nil
}

func getTypedRecoveryStream(ctx context.Context, d *recovery.Destination, namespace, ext, key string) (io.ReadCloser, error) {
	if typed, ok := d.Objects.(recovery.TypedObjects); ok {
		return typed.GetTypedStream(ctx, namespace, ext, key)
	}
	if streamer, ok := d.Objects.(recovery.StreamingObjects); ok {
		return streamer.GetStream(ctx, key)
	}
	raw, err := d.Objects.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(raw)), nil
}

func deleteTypedRecoveryObject(ctx context.Context, d *recovery.Destination, namespace, ext, key string) error {
	if typed, ok := d.Objects.(recovery.TypedObjects); ok {
		return typed.DeleteTyped(ctx, namespace, ext, key)
	}
	return d.Objects.Delete(ctx, key)
}

func listTypedRecoveryObjects(ctx context.Context, d *recovery.Destination, namespace, ext string) ([]string, error) {
	if typed, ok := d.Objects.(recovery.TypedObjects); ok {
		return typed.ListTyped(ctx, namespace, ext)
	}
	return d.Objects.List(ctx)
}
