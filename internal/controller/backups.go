package controller

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"os"
	"time"

	"hostlier/internal/model"
	"hostlier/internal/recovery"
)

// BackupRecord identifies an encrypted backup and its immutable source metadata.
type BackupRecord struct {
	Spec             *model.ResourceSpec     `json:"spec,omitempty"`
	Evidence         *model.DatabaseEvidence `json:"evidence,omitempty"`
	ID               string                  `json:"id"`
	Name             string                  `json:"name"`
	Type             string                  `json:"type"`
	CreatedAt        int64                   `json:"createdAt"`
	Size             int64                   `json:"size"`
	OwnerApplication string                  `json:"ownerApplication,omitempty"`
	OwnerDependency  string                  `json:"ownerDependency,omitempty"`
	SwarmID          string                  `json:"swarmId,omitempty"`
	Policy           string                  `json:"policy,omitempty"`
}

// backupManager defines the optional runtime backup and restore capability.
type backupManager interface {
	// Backup returns a bounded native payload while honoring engine maintenance rules.
	Backup(context.Context, string, model.ResourceContext) ([]byte, error)
	// Restore applies a native payload to an approved independent target.
	Restore(context.Context, string, []byte, model.ResourceContext) error
}

// createBackup releases the state lock during long backup work while retaining operation tracking.
func (c *Controller) createBackup(r *http.Request, resource *ResourceRecord) (any, error) {
	// Reject unexpected payload fields on this bodyless action.
	if err := emptyBody(r); err != nil {
		return nil, err
	}
	// Reject this path: Offline Neo4j backup requires detaching active application dependencies first.
	if resource.Type == "neo4j" && len(c.resourceDependents(resource.Name)) > 0 {
		return nil, model.Err("RESOURCE_IN_USE", "Offline Neo4j backup requires detaching active application dependencies first")
	}
	_, hasStream := c.opts.ResourceManager.(model.StreamingBackupManager)
	_, hasLegacy := c.opts.ResourceManager.(backupManager)
	// Reject this path: Resource backup unavailable.
	if !hasStream && !hasLegacy {
		return nil, model.Err("UNSUPPORTED_OPERATION", "Resource backup unavailable")
	}
	// Reject this path: Resource has active operation.
	if c.resourceBusy(resource.Name) {
		return nil, model.Err("RESOURCE_BUSY", "Resource has active operation")
	}
	credentials, err := c.resourceCredentials(resource.Name, resource.Spec)
	// Require stable protected resource credentials before invoking runtime work.
	if err != nil {
		return nil, err
	}
	id := random()
	op := &Operation{ID: id, Kind: "resource-backup", Name: resource.Name, Status: "queued"}
	c.state.Operations[id] = op
	// Require durable state persistence before reporting success or scheduling side effects.
	if err = c.store.Save(c.state); err != nil {
		delete(c.state.Operations, id)
		return nil, err
	}
	c.wg.Add(1)
	defer c.wg.Done()
	c.mu.Unlock()
	c.execMu.Lock()
	c.mu.Lock()
	op.Status = "running"
	c.signalOperationChange()
	err = c.store.Save(c.state)
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(c.ctx, c.opts.LongOperationTimeout)
	// The accepted backup belongs to the controller even if the caller disconnects.
	var spoolPath string
	var size int64
	var cleanup func()
	// Invoke the resource manager only after running state was persisted.
	if err == nil {
		spoolPath, _, size, cleanup, err = c.backupResourceToFile(ctx, resource.Name, model.ResourceContext{Credentials: credentials, OperationID: id, PackageDigest: resource.Spec.PackageDigest})
	}
	cancel()
	if cleanup != nil {
		defer cleanup()
	}
	c.mu.Lock()
	c.execMu.Unlock()
	// The request handler's state lock is held again on every return path.
	if err != nil {
		op.Status = "failed"
		c.signalOperationChange()
		op.Error = c.publicOperationError(err, "BACKUP_FAILED", "Resource backup failed")
		c.store.Save(c.state)
		return nil, op.Error
	}
	return c.commitBackupFile(resource, op, spoolPath, size, "")
}

// backupBytes loads and decrypts an existing backup for authorized export or restore.
func (c *Controller) backupBytes(id string) ([]byte, error) {
	// Reject this path: Backup not found.
	if _, exists := c.state.Backups[id]; !exists {
		return nil, model.Err("NOT_FOUND", "Backup not found")
	}
	var buf bytes.Buffer
	if _, err := c.store.DecryptBlobToWriter(id+".backup", &buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

const maxInlineBackupExportBytes = 32 << 20

// backupExport exposes backup bytes only through the authenticated export route,
// enforcing strict service ownership isolation when the backup belongs to a service.
func (c *Controller) backupExport(r *http.Request, p []string, actor string) (any, error) {
	// Reject this path: Endpoint not found.
	if r.Method != "GET" || len(p) != 4 || p[3] != "export" {
		return nil, model.Err("NOT_FOUND", "Endpoint not found")
	}
	record, exists := c.state.Backups[p[2]]
	// Reject this path: Backup not found.
	if !exists {
		return nil, model.Err("NOT_FOUND", "Backup not found")
	}
	if !c.actorCanAccessBackup(actor, record) {
		return nil, model.Err("SCOPE_DENIED", "Backup is exclusively owned by another service")
	}
	if record.Size > maxInlineBackupExportBytes {
		return nil, model.Err("BACKUP_TOO_LARGE", "Backup exceeds 32 MiB inline export limit; use chunked export instead")
	}
	backupID := record.ID
	// Decrypt outside c.mu so large exports do not block controller RPCs.
	c.wg.Add(1)
	c.mu.Unlock()
	var buf bytes.Buffer
	_, err := c.store.DecryptBlobToWriter(backupID+".backup", &buf)
	c.mu.Lock()
	c.wg.Done()
	// Reject this path: Backup could not be read.
	if err != nil {
		return nil, model.Err("BACKUP_UNAVAILABLE", "Backup could not be read")
	}
	if int64(buf.Len()) > maxInlineBackupExportBytes {
		return nil, model.Err("BACKUP_TOO_LARGE", "Backup exceeds 32 MiB inline export limit; use chunked export instead")
	}
	out := map[string]any{"data": base64.StdEncoding.EncodeToString(buf.Bytes()), "name": record.Name, "type": record.Type, "backupId": record.ID}
	if record.OwnerApplication != "" {
		out["ownerApplication"] = record.OwnerApplication
	}
	return out, nil
}

// executeRestore restores an approved backup into the separately provisioned target.
func (c *Controller) executeRestore(ctx context.Context, op *Operation, onEvent func(model.Event)) error {
	_, hasStream := c.opts.ResourceManager.(model.StreamingBackupManager)
	_, hasLegacy := c.opts.ResourceManager.(backupManager)
	// Reject this path: Resource restore unavailable.
	if !hasStream && !hasLegacy {
		return model.Err("UNSUPPORTED_OPERATION", "Resource restore unavailable")
	}
	c.mu.Lock()
	if _, exists := c.state.Backups[op.RestoreBackupID]; !exists {
		c.mu.Unlock()
		return model.Err("NOT_FOUND", "Backup not found")
	}
	spoolPath, size, cleanup, err := c.decryptBackupToSpool(op.RestoreBackupID)
	var credentials model.ResourceCredentials
	// Load stable target credentials only after the backup was decrypted.
	if err == nil {
		credentials, err = c.resourceCredentials(op.Name, *op.ResourceSpec)
	}
	c.mu.Unlock()
	if cleanup != nil {
		defer cleanup()
	}
	// Require stable protected resource credentials before invoking runtime work.
	if err != nil {
		return err
	}
	operation := model.ResourceContext{Credentials: credentials, OperationID: op.ID, OnEvent: onEvent, PackageDigest: op.ResourceSpec.PackageDigest}
	if err = c.restoreResourceFromFile(ctx, op.Name, spoolPath, size, operation); err != nil {
		return err
	}
	c.mu.Lock()
	backup := c.state.Backups[op.RestoreBackupID]
	c.mu.Unlock()
	if backup.Evidence != nil {
		verifier, ok := c.opts.ResourceManager.(model.DatabaseRecoveryManager)
		// Reject this request: Native restore verification unavailable.
		if !ok {
			return model.Err("RECOVERY_VERIFY", "Native restore verification unavailable")
		}
		observed, err := verifier.Evidence(ctx, op.Name, operation)
		if err != nil {
			return err
		}
		return recovery.Match(*backup.Evidence, observed, time.Now().UnixMilli())
	}
	return nil
}

// commitBackupFile streams a native backup spool file into a chunk-authenticated encrypted blob
// without enforcing the legacy 64 MiB / 256 MiB in-memory cap.
func (c *Controller) commitBackupFile(resource *ResourceRecord, op *Operation, spoolPath string, size int64, policy string) (any, error) {
	id := op.ID
	op.Status = "failed"
	op.Error = &model.Error{Code: "BACKUP_FAILED", Message: "Backup could not be durably committed"}
	// Persist the final backup operation status on every exit path.
	defer func() { c.store.Save(c.state); c.signalOperationChange() }()
	if size <= 0 {
		return nil, model.Err("BACKUP_SIZE", "Backup must contain data")
	}
	src, err := os.Open(spoolPath)
	if err != nil {
		return nil, err
	}
	written, encErr := c.store.EncryptStreamToBlob(id+".backup", src)
	src.Close()
	if encErr != nil || written != size {
		return nil, model.Err("BACKUP_FAILED", "Backup could not be encrypted durably")
	}
	swarmID := resource.SwarmID
	if swarmID == "" && resource.OwnerApplication != "" {
		swarmID = c.appSwarmID(resource.OwnerApplication)
	}
	specCopy := resource.Spec
	record := BackupRecord{
		ID:               id,
		Name:             resource.Name,
		Type:             resource.Type,
		CreatedAt:        c.opts.Now().UnixMilli(),
		Size:             size,
		Spec:             &specCopy,
		OwnerApplication: resource.OwnerApplication,
		OwnerDependency:  resource.OwnerDependency,
		SwarmID:          swarmID,
		Policy:           policy,
	}
	c.state.Backups[id] = record
	op.Status = "succeeded"
	op.Error = nil
	c.log("Resource backup committed", id, "info")
	out := map[string]any{"backupId": id, "name": record.Name, "type": record.Type, "createdAt": record.CreatedAt, "size": record.Size}
	if record.OwnerApplication != "" {
		out["ownerApplication"] = record.OwnerApplication
	}
	if record.SwarmID != "" {
		out["swarm"] = c.swarmDisplayName(record.SwarmID)
	}
	return out, nil
}
