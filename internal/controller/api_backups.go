package controller

import (
	"net/http"
	"strings"

	"hostlier/internal/store"
)

// apiBackups routes authenticated requests for encrypted backup listing and export,
// enforcing strict per-service isolation for service-owned backups.
func (c *Controller) apiBackups(r *http.Request, p []string, actor string) (any, error) {
	// Monitoring may list receipt metadata without granting backup-content export authority.
	if r.Method == "GET" && len(p) == 2 {
		backups, err := collectionMap[BackupRecord](r.Context(), c.store, "backups", store.CollectionQuery{})
		if err != nil {
			return nil, err
		}
		filterApp := strings.TrimSpace(r.URL.Query().Get("app"))
		filterSwarm := ""
		if rawSwarm := strings.TrimSpace(r.URL.Query().Get("swarm")); rawSwarm != "" {
			group, swarmErr := c.swarm(rawSwarm)
			if swarmErr != nil {
				return nil, swarmErr
			}
			filterSwarm = group.ID
		}
		visible := map[string]BackupRecord{}
		for id, b := range backups {
			if !c.actorCanAccessBackup(actor, b) {
				continue
			}
			if filterApp != "" && b.OwnerApplication != filterApp {
				continue
			}
			if filterSwarm != "" && b.SwarmID != filterSwarm {
				continue
			}
			visible[id] = b
		}
		return map[string]any{"backups": visible}, nil
	}
	if r.Method == "POST" && len(p) == 4 && p[3] == "export-sessions" {
		return c.createBackupExportSession(r, p[2], actor)
	}
	if r.Method == "GET" && len(p) == 4 && p[3] == "chunks" {
		return c.backupExportChunk(r, p[2], actor)
	}
	return c.backupExport(r, p, actor)
}
