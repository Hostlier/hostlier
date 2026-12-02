package controller

import (
	"encoding/base64"
	"net/http"
	"strconv"
	"time"

	"hostlier/internal/model"
)

const (
	defaultExportChunkBytes = 2 << 20 // 2 MiB raw (~2.67 MiB base64 JSON) fits inside the 4 MiB Command reply
	maxExportChunkBytes     = 2 << 20
	exportSessionTTL        = time.Hour
	maxExportSessions       = 256
)

// exportSession is a short-lived, actor-bound data-release grant. It is created only by an
// approved POST (human approval, or an exact-app apps.backups grant) and is the sole authority
// for reading backup bytes over the chunk route.
type exportSession struct {
	ID        string
	Actor     string
	Kind      string // "database" or "volume"
	BackupID  string
	BlobName  string
	Name      string
	Type      string
	OwnerApp  string
	Size      int64
	ExpiresAt int64
}

func (c *Controller) pruneExportSessionsLocked(now int64) {
	for id, sess := range c.exportSessions {
		if sess.ExpiresAt <= now {
			delete(c.exportSessions, id)
		}
	}
}

// createBackupExportSession opens a session for a controller-wide database backup.
// POST /v1/backups/:id/export-sessions always requires retained human approval.
func (c *Controller) createBackupExportSession(r *http.Request, backupID, actor string) (any, error) {
	if err := emptyBody(r); err != nil {
		return nil, err
	}
	record, exists := c.state.Backups[backupID]
	if !exists {
		return nil, model.Err("NOT_FOUND", "Backup not found")
	}
	if !c.actorCanAccessBackup(actor, record) {
		return nil, model.Err("SCOPE_DENIED", "Backup is exclusively owned by another service")
	}
	return c.openExportSessionLocked(actor, "database", record.ID, record.ID+".backup", record.Name, record.Type, record.OwnerApplication, record.Size)
}

func (c *Controller) openExportSessionLocked(actor, kind, backupID, blobName, name, typ, ownerApp string, size int64) (map[string]any, error) {
	now := c.opts.Now().UnixMilli()
	if c.exportSessions == nil {
		c.exportSessions = map[string]exportSession{}
	}
	c.pruneExportSessionsLocked(now)
	if len(c.exportSessions) >= maxExportSessions {
		return nil, model.Err("EXPORT_LIMIT", "Too many active export sessions; retry after existing downloads finish")
	}
	id := random()
	expiresAt := c.opts.Now().Add(exportSessionTTL).UnixMilli()
	c.exportSessions[id] = exportSession{ID: id, Actor: actor, Kind: kind, BackupID: backupID, BlobName: blobName, Name: name, Type: typ, OwnerApp: ownerApp, Size: size, ExpiresAt: expiresAt}
	c.log("Backup export session opened for "+kind+" backup "+backupID, "", "warn")
	out := map[string]any{"sessionId": id, "backupId": backupID, "name": name, "type": typ, "size": size, "chunkSize": defaultExportChunkBytes, "expiresAt": expiresAt}
	if ownerApp != "" {
		out["ownerApplication"] = ownerApp
	}
	return out, nil
}

// exportSessionFor validates that the caller holds a live session for exactly this backup and kind.
func (c *Controller) exportSessionFor(r *http.Request, actor, kind, backupID, ownerApp string) (exportSession, error) {
	id := r.URL.Query().Get("session")
	if id == "" {
		return exportSession{}, model.Err("APPROVAL_REQUIRED", "Backup download requires an approved export session")
	}
	now := c.opts.Now().UnixMilli()
	c.pruneExportSessionsLocked(now)
	sess, ok := c.exportSessions[id]
	if !ok || sess.Actor != actor || sess.Kind != kind || sess.BackupID != backupID || sess.ExpiresAt <= now || (ownerApp != "" && sess.OwnerApp != ownerApp) {
		return exportSession{}, model.Err("SCOPE_DENIED", "Export session is missing, expired, or belongs to another caller")
	}
	return sess, nil
}

func parseChunkQuery(r *http.Request) (offset, limit int64, err error) {
	q := r.URL.Query()
	if raw := q.Get("offset"); raw != "" {
		offset, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || offset < 0 {
			return 0, 0, model.Err("INVALID_REQUEST", "Invalid chunk offset")
		}
	}
	limit = defaultExportChunkBytes
	if raw := q.Get("limit"); raw != "" {
		limit, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || limit <= 0 || limit > maxExportChunkBytes {
			return 0, 0, model.Err("INVALID_REQUEST", "Chunk limit must be between 1 and 2097152 bytes")
		}
	}
	return offset, limit, nil
}

// backupExportChunk serves one authenticated slice of a controller-wide backup.
func (c *Controller) backupExportChunk(r *http.Request, backupID, actor string) (any, error) {
	sess, err := c.exportSessionFor(r, actor, "database", backupID, "")
	if err != nil {
		return nil, err
	}
	return c.serveSessionChunk(r, sess)
}

// serveSessionChunk decrypts one bounded slice outside the controller state lock.
func (c *Controller) serveSessionChunk(r *http.Request, sess exportSession) (any, error) {
	offset, limit, err := parseChunkQuery(r)
	if err != nil {
		return nil, err
	}
	c.mu.Unlock()
	chunk, total, done, readErr := c.store.DecryptBlobChunk(sess.BlobName, offset, limit)
	c.mu.Lock()
	if readErr != nil {
		return nil, model.Err("BACKUP_UNAVAILABLE", "Backup chunk could not be read")
	}
	out := map[string]any{"backupId": sess.BackupID, "name": sess.Name, "type": sess.Type, "offset": offset, "nextOffset": offset + int64(len(chunk)), "size": total, "done": done, "data": base64.StdEncoding.EncodeToString(chunk)}
	if sess.OwnerApp != "" {
		out["ownerApplication"] = sess.OwnerApp
	}
	return out, nil
}
