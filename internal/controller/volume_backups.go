package controller

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"hostlier/internal/config"
	"hostlier/internal/model"
	"hostlier/internal/recovery"
)

// VolumeBackupRecord identifies an encrypted application volume snapshot strictly bound to its owning service.
type VolumeBackupRecord struct {
	ID          string `json:"id"`
	Application string `json:"application"`
	Volume      string `json:"volume"`
	SwarmID     string `json:"swarmId,omitempty"`
	CreatedAt   int64  `json:"createdAt"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
	Policy      string `json:"policy,omitempty"`
	Destination string `json:"destination,omitempty"`
	ObjectKey   string `json:"objectKey,omitempty"`
	Quiesced    bool   `json:"quiesced,omitempty"`
}

func volumeBackupPolicyName(app, vol string) string {
	return "vol-" + app + "-" + vol
}

// reconcileServiceVolumeAutoBackups syncs automatic volume backup policies declared under volumes.<name>.backup.
func (c *Controller) reconcileServiceVolumeAutoBackups(op *Operation) {
	appName := op.Spec.Name
	swarmID := model.SwarmName(op.SwarmID)
	if app := c.state.Applications[appName]; app != nil && app.SwarmID != "" {
		swarmID = model.SwarmName(app.SwarmID)
	}
	active := map[string]bool{}
	now := c.opts.Now()

	for volName, vol := range op.Spec.Volumes {
		policyName := volumeBackupPolicyName(appName, volName)
		if vol.Backup == nil {
			if existing := c.state.BackupPolicies[policyName]; existing != nil && existing.OwnerApplication == appName && existing.TargetKind == "volume" {
				existing.Enabled = false
			}
			continue
		}
		interval, err := config.ParseBackupInterval(vol.Backup.Every)
		if err != nil {
			continue
		}
		localOnly := vol.Backup.Destination == ""
		destID := vol.Backup.Destination
		destFP := ""
		if !localOnly {
			if d := c.opts.RecoveryDestinations[destID]; d != nil {
				destFP = d.Fingerprint()
			} else {
				continue
			}
		}
		active[policyName] = true
		everySec := int64(interval / time.Second)
		nextRun := now.Add(interval).UnixMilli()
		if existing := c.state.BackupPolicies[policyName]; existing != nil && existing.OwnerApplication == appName && existing.TargetKind == "volume" && existing.Enabled && existing.EverySeconds == everySec && existing.NextRun > now.UnixMilli() {
			nextRun = existing.NextRun
		}
		c.state.BackupPolicies[policyName] = &BackupPolicy{
			TargetKind:             "volume",
			LocalOnly:              localOnly,
			Name:                   policyName,
			Resource:               appName + "/" + volName,
			Destination:            destID,
			DestinationFingerprint: destFP,
			EverySeconds:           everySec,
			Retain:                 vol.Backup.Retain,
			Enabled:                true,
			NextRun:                nextRun,
			OwnerApplication:       appName,
			OwnerDependency:        volName,
			SwarmID:                swarmID,
		}
	}
	for name, pol := range c.state.BackupPolicies {
		if pol != nil && pol.TargetKind == "volume" && pol.OwnerApplication == appName && !active[name] {
			pol.Enabled = false
		}
	}
}

func (c *Controller) queueVolumeBackup(policy *BackupPolicy) (any, error) {
	if !c.backupPolicyLive(policy) {
		return nil, model.Err("RECOVERY_POLICY", "Volume backup policy authority expired or destination changed")
	}
	if _, ok := c.opts.Runtime.(model.VolumeBackupManager); !ok {
		return nil, model.Err("RECOVERY_UNSUPPORTED", "Runtime does not support volume backups")
	}
	id := random()
	job := &RecoveryJob{
		ID:                     id,
		Kind:                   "volume-backup",
		Status:                 "queued",
		Phase:                  "accepted",
		Source:                 policy.Resource,
		Destination:            policy.Destination,
		DestinationFingerprint: policy.DestinationFingerprint,
		Policy:                 policy.Name,
		CreatedAt:              c.opts.Now().UnixMilli(),
		OwnerApplication:       policy.OwnerApplication,
		OwnerDependency:        policy.OwnerDependency,
		SwarmID:                policy.SwarmID,
	}
	return c.acceptRecoveryJob(job)
}

func (c *Controller) runVolumeBackupJob(ctx context.Context, job *RecoveryJob) error {
	if !c.recoveryPolicyEnabled(job.Policy) {
		return model.Err("RECOVERY_POLICY", "Scheduled authority was disabled or revoked before execution")
	}
	record, err := c.executeVolumeBackup(ctx, job.ID, job.OwnerApplication, job.OwnerDependency, job.SwarmID, job.Policy, job.Destination, job.DestinationFingerprint, job.CreatedAt)
	if err != nil {
		return err
	}
	c.mu.Lock()
	if retained := c.state.RecoveryJobs[job.ID]; retained != nil {
		retained.ObjectKey = record.ObjectKey
	}
	c.mu.Unlock()
	return c.retainVolumeBackups(ctx, job)
}

func (c *Controller) executeVolumeBackup(ctx context.Context, id, appName, volName, swarmID, policyName, destID, destFP string, createdAt int64) (VolumeBackupRecord, error) {
	mgr, ok := c.opts.Runtime.(model.VolumeBackupManager)
	if !ok {
		return VolumeBackupRecord{}, model.Err("UNSUPPORTED_OPERATION", "Volume backup unavailable on this runtime")
	}
	spool, spoolPath, cleanup, err := c.newBackupSpoolFile("vol-backup-*.tar")
	if err != nil {
		return VolumeBackupRecord{}, err
	}
	defer cleanup()

	hasher := sha256.New()
	size, err := mgr.BackupVolumeTo(ctx, appName, volName, io.MultiWriter(spool, hasher))
	if err == nil {
		err = spool.Sync()
	}
	closeErr := spool.Close()
	if err != nil {
		return VolumeBackupRecord{}, err
	}
	if closeErr != nil {
		return VolumeBackupRecord{}, closeErr
	}
	if size <= 0 {
		return VolumeBackupRecord{}, model.Err("BACKUP_SIZE", "Volume backup archive is empty")
	}
	digest := hex.EncodeToString(hasher.Sum(nil))

	// Encrypt into local chunk-authenticated blob (HOSTLIER-BLOB-v2).
	src, err := os.Open(spoolPath)
	if err != nil {
		return VolumeBackupRecord{}, err
	}
	written, encErr := c.store.EncryptStreamToBlob(id+".volbackup", src)
	src.Close()
	if encErr != nil || written != size {
		_ = c.store.DeleteBlob(id + ".volbackup")
		return VolumeBackupRecord{}, model.Err("BACKUP_FAILED", "Volume backup could not be encrypted durably")
	}
	if verified, verErr := c.store.DecryptBlobToWriter(id+".volbackup", io.Discard); verErr != nil || verified != size {
		_ = c.store.DeleteBlob(id + ".volbackup")
		return VolumeBackupRecord{}, model.Err("BACKUP_FAILED", "Volume backup read-back verification failed")
	}

	objectKey := ""
	if destID != "" {
		d, dErr := c.recoveryDestination(destID, destFP)
		if dErr != nil {
			return VolumeBackupRecord{}, dErr
		}
		if err = c.uploadVolumeBackupOffsite(ctx, d, id, appName, volName, swarmID, digest, size, createdAt, spoolPath); err != nil {
			return VolumeBackupRecord{}, err
		}
		objectKey = id
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state.VolumeBackups == nil {
		c.state.VolumeBackups = map[string]VolumeBackupRecord{}
	}
	record := VolumeBackupRecord{
		ID:          id,
		Application: appName,
		Volume:      volName,
		SwarmID:     swarmID,
		CreatedAt:   createdAt,
		Size:        size,
		SHA256:      digest,
		Policy:      policyName,
		Destination: destID,
		ObjectKey:   objectKey,
	}
	c.state.VolumeBackups[id] = record
	c.state.Generation++
	if err = c.store.Save(c.state); err != nil {
		delete(c.state.VolumeBackups, id)
		return VolumeBackupRecord{}, err
	}
	return record, nil
}

func (c *Controller) uploadVolumeBackupOffsite(ctx context.Context, d *recovery.Destination, id, appName, volName, swarmID, digest string, size, createdAt int64, spoolPath string) error {
	sealed, sealedPath, cleanup, err := c.newBackupSpoolFile("vol-s3-*.hvb")
	if err != nil {
		return err
	}
	defer cleanup()
	src, err := os.Open(spoolPath)
	if err != nil {
		sealed.Close()
		return err
	}
	meta := recovery.VolumeBundleMeta{
		Version:          1,
		ID:               id,
		OwnerApplication: appName,
		SwarmID:          swarmID,
		Volume:           volName,
		CreatedAt:        createdAt,
		SHA256:           digest,
		Size:             size,
	}
	sealErr := recovery.SealVolumeStream(d.Key, meta, src, sealed)
	src.Close()
	if sealErr == nil {
		sealErr = sealed.Sync()
	}
	closeErr := sealed.Close()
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
	if err = putTypedRecoveryFile(ctx, d, "volumes", ".hvb", id, sealedPath, sealedSize); err != nil {
		return err
	}
	rc, err := getTypedRecoveryStream(ctx, d, "volumes", ".hvb", id)
	if err != nil {
		return err
	}
	defer rc.Close()
	h := sha256.New()
	checked, err := recovery.OpenVolumeStream(d.Key, io.TeeReader(rc, h), io.Discard)
	if err != nil || checked.ID != id || checked.SHA256 != digest || hex.EncodeToString(h.Sum(nil)) != sealedDigest {
		return errors.New("S3 volume backup read-back verification failed")
	}
	return nil
}

func (c *Controller) retainVolumeBackups(ctx context.Context, job *RecoveryJob) error {
	c.mu.Lock()
	policy := c.state.BackupPolicies[job.Policy]
	keep := 1
	if policy != nil && policy.Retain >= 1 {
		keep = policy.Retain
	}
	var matching []VolumeBackupRecord
	for _, vb := range c.state.VolumeBackups {
		if vb.Policy == job.Policy && vb.Application == job.OwnerApplication && vb.Volume == job.OwnerDependency {
			matching = append(matching, vb)
		}
	}
	c.mu.Unlock()
	if len(matching) <= keep {
		return nil
	}
	sort.Slice(matching, func(i, j int) bool {
		if matching[i].CreatedAt == matching[j].CreatedAt {
			return matching[i].ID > matching[j].ID
		}
		return matching[i].CreatedAt > matching[j].CreatedAt
	})
	if _, err := c.store.DecryptBlobToWriter(matching[0].ID+".volbackup", io.Discard); err != nil {
		return errors.New("volume retention survivor unreadable")
	}
	for _, old := range matching[keep:] {
		if old.Destination != "" && old.ObjectKey != "" {
			if d, err := c.recoveryDestination(old.Destination, job.DestinationFingerprint); err == nil {
				_ = deleteTypedRecoveryObject(ctx, d, "volumes", ".hvb", old.ObjectKey)
			}
		}
		_ = c.store.DeleteBlob(old.ID + ".volbackup")
		c.mu.Lock()
		delete(c.state.VolumeBackups, old.ID)
		_ = c.store.Save(c.state)
		c.mu.Unlock()
	}
	return nil
}

// apiAppVolumes handles strictly service-isolated volume backup and recovery over native gRPC Controller.Command:
//   - GET  /v1/apps/:app/volumes/backups
//   - GET  /v1/apps/:app/volumes/backups/:id/chunks
//   - POST /v1/apps/:app/volumes/:vol/backup
//   - POST /v1/apps/:app/volumes/:vol/restore
func (c *Controller) apiAppVolumes(r *http.Request, p []string, app *Application, actor string) (any, error) {
	if !c.actorHasServiceBackupGrant(actor, app.Name) {
		return nil, model.Err("SCOPE_DENIED", "Volume backup access requires explicit permission for this application")
	}
	if r.Method == "GET" && len(p) == 5 && p[4] == "backups" {
		backups := map[string]VolumeBackupRecord{}
		for id, vb := range c.state.VolumeBackups {
			if vb.Application == app.Name {
				backups[id] = vb
			}
		}
		policies := map[string]*BackupPolicy{}
		for name, pol := range c.state.BackupPolicies {
			if pol != nil && pol.TargetKind == "volume" && pol.OwnerApplication == app.Name {
				policies[name] = pol
			}
		}
		return map[string]any{"application": app.Name, "swarm": c.swarmDisplayName(c.appSwarmID(app.Name)), "backups": backups, "policies": policies}, nil
	}
	// POST /v1/apps/:app/volumes/backups/:id/export-sessions — approved data release for this owning service only.
	if r.Method == "POST" && len(p) == 7 && p[4] == "backups" && p[6] == "export-sessions" {
		if err := emptyBody(r); err != nil {
			return nil, err
		}
		vb, ok := c.state.VolumeBackups[p[5]]
		if !ok || vb.Application != app.Name {
			return nil, model.Err("NOT_FOUND", "Volume backup not found for this application")
		}
		return c.openExportSessionLocked(actor, "volume", vb.ID, vb.ID+".volbackup", vb.Application+"/"+vb.Volume, "volume", vb.Application, vb.Size)
	}
	// GET /v1/apps/:app/volumes/backups/:id/chunks?session=… — chunked gRPC download under an approved session.
	if r.Method == "GET" && len(p) == 7 && p[4] == "backups" && p[6] == "chunks" {
		vb, ok := c.state.VolumeBackups[p[5]]
		if !ok || vb.Application != app.Name {
			return nil, model.Err("NOT_FOUND", "Volume backup not found for this application")
		}
		sess, err := c.exportSessionFor(r, actor, "volume", vb.ID, app.Name)
		if err != nil {
			return nil, err
		}
		return c.serveSessionChunk(r, sess)
	}
	if r.Method == "POST" && len(p) == 6 && p[5] == "backup" {
		return c.triggerAppVolumeBackup(r, app, p[4], actor)
	}
	if r.Method == "POST" && len(p) == 6 && p[5] == "restore" {
		return c.restoreAppVolume(r, app, p[4])
	}
	return endpointNotFound()
}

func (c *Controller) triggerAppVolumeBackup(r *http.Request, app *Application, volName, actor string) (any, error) {
	if _, ok := app.Spec.Volumes[volName]; !ok {
		return nil, model.Err("NOT_FOUND", "Declared volume not found on application")
	}
	var body struct {
		Destination string `json:"destination,omitempty"`
		Stop        bool   `json:"stop,omitempty"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(raw))) > 0 {
		r.Body = io.NopCloser(bytes.NewReader(raw))
		if err = decode(r, &body); err != nil {
			return nil, err
		}
	}
	if body.Stop {
		if c.busy(app.Name) {
			return nil, model.Err("APP_BUSY", "Application has active operation")
		}
		execCheck := &controllerInfraExecutor{c: c}
		if !execCheck.actorHasAppAction(actor, app.Name, model.AppsStop) || !execCheck.actorHasAppAction(actor, app.Name, model.AppsStart) {
			return nil, model.Err("SCOPE_DENIED", "Quiesced volume backup (--stop) requires apps.stop and apps.start permissions")
		}
	}
	destID := body.Destination
	destFP := ""
	if destID != "" {
		d := c.opts.RecoveryDestinations[destID]
		if d == nil {
			return nil, model.Err("RECOVERY_DESTINATION", "Configured destination not found")
		}
		destFP = d.Fingerprint()
	}
	id := random()
	appName := app.Name
	swarmID := c.appSwarmID(appName)
	createdAt := c.opts.Now().UnixMilli()
	wasRunning := app.Status == "running" && model.DesiredReplicas(app.Spec) > 0
	alreadyStopped := app.Status == "stopped" || model.DesiredReplicas(app.Spec) == 0
	previous := app.Deployment
	quiesced := alreadyStopped || (body.Stop && wasRunning)

	c.wg.Add(1)
	defer c.wg.Done()
	c.mu.Unlock()
	c.execMu.Lock()
	ctx, cancel := context.WithTimeout(c.ctx, c.opts.LongOperationTimeout)
	var stopErr error
	stoppedForBackup := false
	if body.Stop && wasRunning {
		stopErr = c.opts.Runtime.Action(ctx, appName, "stop", model.ActionContext{Application: &previous})
		if stopErr == nil {
			stoppedForBackup = true
			c.mu.Lock()
			if cur := c.state.Applications[appName]; cur != nil {
				cur.Status = "stopped"
			}
			c.mu.Unlock()
		}
	}
	var rec VolumeBackupRecord
	var backupErr error
	if stopErr != nil {
		backupErr = stopErr
	} else {
		rec, backupErr = c.executeVolumeBackup(ctx, id, appName, volName, swarmID, "", destID, destFP, createdAt)
	}
	var restartErr error
	if stoppedForBackup {
		rctx, rcancel := context.WithTimeout(c.ctx, 2*time.Minute)
		restartErr = c.opts.Runtime.Action(rctx, appName, "start", model.ActionContext{Application: &previous})
		rcancel()
		c.mu.Lock()
		if cur := c.state.Applications[appName]; cur != nil {
			if restartErr == nil {
				cur.Status = "running"
			}
			_ = c.store.Save(c.state)
		}
		c.mu.Unlock()
	}
	cancel()
	c.execMu.Unlock()
	c.mu.Lock()
	if backupErr != nil {
		return nil, backupErr
	}
	if quiesced {
		rec.Quiesced = true
		if saved, exists := c.state.VolumeBackups[rec.ID]; exists {
			saved.Quiesced = true
			c.state.VolumeBackups[rec.ID] = saved
			_ = c.store.Save(c.state)
		}
	}
	if restartErr != nil {
		return nil, model.Err("RUNTIME_FAILED", "Volume backup succeeded ("+rec.ID+") but restarting application failed; inspect and start manually")
	}
	return rec, nil
}

func (c *Controller) reserveVolumeRestoreLocked(appName string) error {
	if c.busy(appName) {
		return model.Err("APP_BUSY", "Application has an active operation")
	}
	if c.volumeRestores == nil {
		c.volumeRestores = map[string]bool{}
	}
	c.volumeRestores[appName] = true
	return nil
}

func (c *Controller) releaseVolumeRestoreLocked(appName string) {
	delete(c.volumeRestores, appName)
}

func (c *Controller) restoreAppVolume(r *http.Request, app *Application, volName string) (any, error) {
	if _, ok := app.Spec.Volumes[volName]; !ok {
		return nil, model.Err("NOT_FOUND", "Declared volume not found on application")
	}
	// Require writers to be stopped before mutating an application volume.
	if app.Status != "stopped" && model.DesiredReplicas(app.Spec) > 0 {
		return nil, model.Err("APP_BUSY", "Stop the application before restoring its volume")
	}
	var body struct {
		BackupID string `json:"backupId"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	vb, ok := c.state.VolumeBackups[body.BackupID]
	if !ok || vb.Application != app.Name || vb.Volume != volName {
		return nil, model.Err("NOT_FOUND", "Volume backup not found for this application and volume")
	}
	mgr, ok := c.opts.Runtime.(model.VolumeBackupManager)
	if !ok {
		return nil, model.Err("UNSUPPORTED_OPERATION", "Volume restore unavailable on this runtime")
	}
	targetApp := app.Name
	if err := c.reserveVolumeRestoreLocked(targetApp); err != nil {
		return nil, err
	}
	blobName := vb.ID + ".volbackup"
	backupID := vb.ID

	// Release c.mu BEFORE decrypting potentially multi-gigabyte volume backups so controller RPCs stay responsive.
	c.wg.Add(1)
	defer c.wg.Done()
	c.mu.Unlock()

	spool, spoolPath, cleanup, err := c.newBackupSpoolFile("vol-restore-*.tar")
	if err != nil {
		c.mu.Lock()
		c.releaseVolumeRestoreLocked(targetApp)
		return nil, err
	}
	defer cleanup()
	size, decErr := c.store.DecryptBlobToWriter(blobName, spool)
	if decErr == nil {
		decErr = spool.Sync()
	}
	closeErr := spool.Close()
	if decErr != nil || closeErr != nil {
		c.mu.Lock()
		c.releaseVolumeRestoreLocked(targetApp)
		return nil, model.Err("BACKUP_UNAVAILABLE", "Volume backup could not be decrypted")
	}

	c.execMu.Lock()
	// Re-verify under c.mu after acquiring execMu that the application still exists, stays stopped, and declares volName.
	c.mu.Lock()
	currentApp := c.state.Applications[targetApp]
	var verifyErr error
	if currentApp == nil || currentApp.Status == "deleted" {
		verifyErr = model.Err("NOT_FOUND", "Application no longer exists")
	} else if _, hasVol := currentApp.Spec.Volumes[volName]; !hasVol {
		verifyErr = model.Err("NOT_FOUND", "Declared volume no longer exists on application")
	} else if currentApp.Status != "stopped" && model.DesiredReplicas(currentApp.Spec) > 0 {
		verifyErr = model.Err("APP_BUSY", "Application is no longer stopped; aborting volume restore")
	}
	c.mu.Unlock()

	var restoreErr error
	if verifyErr != nil {
		restoreErr = verifyErr
	} else {
		ctx, cancel := context.WithTimeout(c.ctx, c.opts.LongOperationTimeout)
		src, openErr := os.Open(spoolPath)
		if openErr != nil {
			restoreErr = openErr
		} else {
			restoreErr = mgr.RestoreVolumeFrom(ctx, targetApp, volName, src, size)
			src.Close()
		}
		cancel()
	}
	c.execMu.Unlock()
	c.mu.Lock()
	c.releaseVolumeRestoreLocked(targetApp)
	if restoreErr != nil {
		return nil, restoreErr
	}
	c.log("Application volume restored: "+targetApp+"/"+volName, backupID, "info")
	return map[string]any{"restored": true, "application": targetApp, "volume": volName, "backupId": backupID, "bytes": size}, nil
}
