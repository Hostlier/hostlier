package controller

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"hostlier/internal/config"
	"hostlier/internal/model"
)

func serviceBackupPolicyName(app, dep string) string {
	return "svc-" + app + "-" + dep
}

// reconcileServiceAutoBackups creates, updates, or disables automatic DB backup policies
// declared on a service's provisioned dependencies, strictly bound to the owning service.
func (c *Controller) reconcileServiceAutoBackups(op *Operation) {
	appName := op.Spec.Name
	swarmID := model.SwarmName(op.SwarmID)
	if app := c.state.Applications[appName]; app != nil && app.SwarmID != "" {
		swarmID = model.SwarmName(app.SwarmID)
	}
	active := map[string]bool{}
	now := c.opts.Now()

	for key, dep := range op.Spec.Dependencies {
		if dep.Source != "provision" {
			continue
		}
		resName := appName + "-" + key
		res := c.state.Resources[resName]
		if res != nil && res.OwnerApplication == appName {
			res.SwarmID = swarmID
		}
		policyName := serviceBackupPolicyName(appName, key)
		if dep.Backup == nil {
			if existing := c.state.BackupPolicies[policyName]; existing != nil && existing.OwnerApplication == appName {
				existing.Enabled = false
			}
			continue
		}
		interval, err := config.ParseBackupInterval(dep.Backup.Every)
		if err != nil || res == nil {
			continue
		}
		active[policyName] = true
		everySec := int64(interval / time.Second)
		localOnly := dep.Backup.Destination == ""
		destID := dep.Backup.Destination
		destFP := ""
		if !localOnly {
			if d := c.opts.RecoveryDestinations[destID]; d != nil {
				destFP = d.Fingerprint()
			} else {
				continue
			}
		}
		nextRun := now.Add(interval).UnixMilli()
		if existing := c.state.BackupPolicies[policyName]; existing != nil && existing.OwnerApplication == appName && existing.Enabled && existing.EverySeconds == everySec && existing.NextRun > now.UnixMilli() {
			nextRun = existing.NextRun
		}
		c.state.BackupPolicies[policyName] = &BackupPolicy{
			Name:                   policyName,
			Resource:               res.Name,
			Destination:            destID,
			DestinationFingerprint: destFP,
			EverySeconds:           everySec,
			Retain:                 dep.Backup.Retain,
			Spec:                   res.Spec,
			Enabled:                true,
			NextRun:                nextRun,
			LocalOnly:              localOnly,
			OwnerApplication:       appName,
			OwnerDependency:        key,
			SwarmID:                swarmID,
		}
	}

	// Disable any stale auto-backup policy whose dependency was removed from the service spec.
	for name, policy := range c.state.BackupPolicies {
		if policy != nil && policy.TargetKind != "volume" && policy.OwnerApplication == appName && !active[name] {
			policy.Enabled = false
		}
	}
	c.reconcileServiceVolumeAutoBackups(op)
}

// disableServiceAutoBackups stops scheduled backups when the owning service is deleted.
func (c *Controller) disableServiceAutoBackups(appName string) {
	for _, policy := range c.state.BackupPolicies {
		if policy != nil && policy.OwnerApplication == appName {
			policy.Enabled = false
		}
	}
}

// moveServiceBackupsSwarm keeps service-owned DBs, backup policies, and backup records
// aligned with the service's current swarm while preserving strict OwnerApplication binding.
func (c *Controller) moveServiceBackupsSwarm(appName, newSwarmID string) {
	for _, res := range c.state.Resources {
		if res != nil && res.OwnerApplication == appName {
			res.SwarmID = newSwarmID
		}
	}
	for _, policy := range c.state.BackupPolicies {
		if policy != nil && policy.OwnerApplication == appName {
			policy.SwarmID = newSwarmID
		}
	}
	for id, b := range c.state.Backups {
		if b.OwnerApplication == appName {
			b.SwarmID = newSwarmID
			c.state.Backups[id] = b
		}
	}
	for id, vb := range c.state.VolumeBackups {
		if vb.Application == appName {
			vb.SwarmID = newSwarmID
			c.state.VolumeBackups[id] = vb
		}
	}
}

// runLocalScheduledBackup streams a service-owned DB backup into encrypted local storage,
// verifies read-back decryption, tags it exclusively to OwnerApplication, and prunes old copies.
func (c *Controller) runLocalScheduledBackup(ctx context.Context, job *RecoveryJob) error {
	if !c.recoveryPolicyEnabled(job.Policy) {
		return model.Err("RECOVERY_POLICY", "Scheduled authority was disabled or revoked before execution")
	}
	credentials, err := c.recoveryCredentials(job.Source, job.SourceSpec)
	if err != nil {
		return err
	}
	if err = c.updateRecoveryPhase(job.ID, "native-backup"); err != nil {
		return err
	}
	spoolPath, _, size, cleanup, err := c.backupResourceToFile(ctx, job.Source, recoveryOperation(job, job.SourceSpec, credentials))
	if err != nil {
		return err
	}
	defer cleanup()

	if err = c.updateRecoveryPhase(job.ID, "encrypt-store"); err != nil {
		return err
	}
	src, err := os.Open(spoolPath)
	if err != nil {
		return err
	}
	written, encErr := c.store.EncryptStreamToBlob(job.ID+".backup", src)
	src.Close()
	if encErr != nil || written != size {
		_ = c.store.DeleteBlob(job.ID + ".backup")
		return errors.New("local backup encryption failed")
	}

	if err = c.updateRecoveryPhase(job.ID, "verify-readback"); err != nil {
		return err
	}
	if verified, verErr := c.store.DecryptBlobToWriter(job.ID+".backup", io.Discard); verErr != nil || verified != size {
		_ = c.store.DeleteBlob(job.ID + ".backup")
		return errors.New("local backup read-back verification failed")
	}

	c.mu.Lock()
	specCopy := job.SourceSpec
	record := BackupRecord{
		ID:               job.ID,
		Name:             job.Source,
		Type:             job.SourceSpec.Type,
		CreatedAt:        job.CreatedAt,
		Size:             size,
		Spec:             &specCopy,
		OwnerApplication: job.OwnerApplication,
		OwnerDependency:  job.OwnerDependency,
		SwarmID:          job.SwarmID,
		Policy:           job.Policy,
	}
	c.state.Backups[job.ID] = record
	saveErr := c.store.Save(c.state)
	c.mu.Unlock()
	if saveErr != nil {
		return saveErr
	}
	return c.retainLocalPolicyBackups(job)
}

func (c *Controller) retainLocalPolicyBackups(job *RecoveryJob) error {
	if err := c.updateRecoveryPhase(job.ID, "retention"); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	policy := c.state.BackupPolicies[job.Policy]
	keep := 1
	if policy != nil && policy.Retain >= 1 {
		keep = policy.Retain
	}
	var matching []BackupRecord
	for _, b := range c.state.Backups {
		if b.Policy == job.Policy && b.OwnerApplication == job.OwnerApplication && b.Name == job.Source {
			matching = append(matching, b)
		}
	}
	if len(matching) <= keep {
		return nil
	}
	sort.Slice(matching, func(i, j int) bool {
		if matching[i].CreatedAt == matching[j].CreatedAt {
			return matching[i].ID > matching[j].ID
		}
		return matching[i].CreatedAt > matching[j].CreatedAt
	})
	// Re-verify the newest surviving backup before pruning any older copy.
	if _, err := c.store.DecryptBlobToWriter(matching[0].ID+".backup", io.Discard); err != nil {
		return errors.New("retention survivor unreadable")
	}
	for _, old := range matching[keep:] {
		if err := c.store.DeleteBlob(old.ID + ".backup"); err != nil {
			return err
		}
		delete(c.state.Backups, old.ID)
	}
	return c.store.Save(c.state)
}

// actorCanAccessBackup enforces strict per-service isolation for service-owned DB backups.
// Unrestricted owner/local callers can access backups; scoped actors require an explicit
// apps.backups grant naming the exact owning service in its current swarm (never sibling services).
func (c *Controller) actorCanAccessBackup(actor string, b BackupRecord) bool {
	if c.unrestrictedSwarmActor(actor) {
		return true
	}
	if b.OwnerApplication == "" {
		return false
	}
	return c.actorHasServiceBackupGrant(actor, b.OwnerApplication)
}

// actorHasServiceBackupGrant requires an active apps.backups grant explicitly targeting appName
// in its current swarm—a swarm-wide grant without exact app targeting does not grant cross-service DB backup access.
func (c *Controller) actorHasServiceBackupGrant(actor, appName string) bool {
	if c.unrestrictedSwarmActor(actor) {
		return true
	}
	swarmID := c.appSwarmID(appName)
	for _, g := range c.state.Authorizations {
		if g.Device != actor || g.Host != "local" || !c.authorizationLive(g) {
			continue
		}
		if g.Scope == "all" {
			return true
		}
		if g.Scope == "actions" && containsName(g.Actions, model.AppsBackups) && grantSwarmMatches(g, swarmID) && grantCoversApp(g, appName) {
			return true
		}
	}
	return false
}

// apiAppBackups exposes strictly service-scoped DB backup operations under /v1/apps/:app/backups.
func (c *Controller) apiAppBackups(r *http.Request, p []string, app *Application, actor string) (any, error) {
	if !c.actorHasServiceBackupGrant(actor, app.Name) {
		return nil, model.Err("SCOPE_DENIED", "Service backup access requires explicit permission for this application")
	}
	// GET /v1/apps/:app/backups — list ONLY backups and auto-backup policies owned by this service.
	if r.Method == "GET" && len(p) == 4 {
		backups := map[string]BackupRecord{}
		for id, b := range c.state.Backups {
			if b.OwnerApplication == app.Name {
				backups[id] = b
			}
		}
		policies := map[string]*BackupPolicy{}
		for name, pol := range c.state.BackupPolicies {
			if pol != nil && pol.OwnerApplication == app.Name {
				policies[name] = pol
			}
		}
		return map[string]any{"application": app.Name, "swarm": c.swarmDisplayName(c.appSwarmID(app.Name)), "backups": backups, "policies": policies}, nil
	}
	// POST /v1/apps/:app/backups — trigger an immediate backup of one of this service's owned DBs.
	if r.Method == "POST" && len(p) == 4 {
		return c.triggerAppBackup(r, app)
	}
	// POST /v1/apps/:app/backups/:backupId/export-sessions — approved data release for this owning service only.
	if r.Method == "POST" && len(p) == 6 && p[5] == "export-sessions" {
		if err := emptyBody(r); err != nil {
			return nil, err
		}
		record, exists := c.state.Backups[p[4]]
		if !exists || record.OwnerApplication != app.Name {
			return nil, model.Err("NOT_FOUND", "Backup not found for this application")
		}
		return c.openExportSessionLocked(actor, "database", record.ID, record.ID+".backup", record.Name, record.Type, record.OwnerApplication, record.Size)
	}
	// GET /v1/apps/:app/backups/:backupId/chunks?session=… — chunked gRPC download under an approved session.
	if r.Method == "GET" && len(p) == 6 && p[5] == "chunks" {
		record, exists := c.state.Backups[p[4]]
		if !exists || record.OwnerApplication != app.Name {
			return nil, model.Err("NOT_FOUND", "Backup not found for this application")
		}
		sess, err := c.exportSessionFor(r, actor, "database", record.ID, app.Name)
		if err != nil {
			return nil, err
		}
		return c.serveSessionChunk(r, sess)
	}
	// POST /v1/apps/:app/backups/:backupId/restore — plan restore strictly for this owning service.
	if r.Method == "POST" && len(p) == 6 && p[5] == "restore" {
		return c.planAppBackupRestore(r, app, p[4], actor)
	}
	return endpointNotFound()
}

func (c *Controller) triggerAppBackup(r *http.Request, app *Application) (any, error) {
	var body struct {
		Dependency string `json:"dependency"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(raw))) > 0 {
		r.Body = io.NopCloser(strings.NewReader(string(raw)))
		if err = decode(r, &body); err != nil {
			return nil, err
		}
	} else {
		r.Body = io.NopCloser(strings.NewReader(""))
	}

	var owned []*ResourceRecord
	for _, res := range c.state.Resources {
		if res != nil && res.OwnerApplication == app.Name && res.Status != "deleted" {
			if body.Dependency == "" || res.OwnerDependency == body.Dependency || res.Name == body.Dependency {
				owned = append(owned, res)
			}
		}
	}
	if len(owned) == 0 {
		return nil, model.Err("NOT_FOUND", "No owned database found for this application")
	}
	if len(owned) > 1 {
		return nil, model.Err("INVALID_BACKUP", "Specify dependency name when an application owns multiple databases")
	}
	r.Body = io.NopCloser(strings.NewReader(""))
	return c.createBackup(r, owned[0])
}

func (c *Controller) planAppBackupRestore(r *http.Request, app *Application, backupID, actor string) (any, error) {
	record, exists := c.state.Backups[backupID]
	if !exists || record.OwnerApplication != app.Name {
		return nil, model.Err("NOT_FOUND", "Backup not found for this application")
	}
	var body struct {
		Target  string `json:"target"`
		Storage string `json:"storage"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	storage := body.Storage
	if storage == "" && record.Spec != nil {
		storage = record.Spec.Storage
	}
	req := resourcePlanRequest{
		Spec: model.ResourceSpec{
			Name:    body.Target,
			Type:    record.Type,
			Storage: storage,
		},
		RestoreBackupID:  backupID,
		OwnerApplication: app.Name,
	}
	return c.makeResourcePlanFromRequest(r.Context(), req, actor)
}
