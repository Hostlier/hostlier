package localui

import (
	"hostlier/internal/model"
	"net/http"
	"net/url"
)

// inventoryReadRoutes excludes payload exports, encrypted secrets and arbitrary remote proxy targets.
var inventoryReadRoutes = map[string]string{
	"/api/tunnels":                 "/v1/tunnels",
	"/api/deployments":             "/v1/apps",
	"/api/operations":              "/v1/status",
	"/api/resources":               "/v1/resources?observed=false",
	"/api/hosts":                   "/v1/hosts",
	"/api/swarms":                  "/v1/swarms",
	"/api/workflows":               "/v1/workflow-runs",
	"/api/functions":               "/v1/functions",
	"/api/packages":                "/v1/packages",
	"/api/memory":                  "/v1/memory",
	"/api/controller/capabilities": "/v1/controller/capabilities",
	"/api/recovery/jobs":           "/v1/recovery-jobs",
	"/api/recovery/policies":       "/v1/backup-policies",
	"/api/recovery/backups":        "/v1/backups",
	"/api/recovery/destinations":   "/v1/backup-destinations",
	"/api/access/clients":          "/v1/clients",
	"/api/access/authorizations":   "/v1/authorizations",
	"/api/access/approval":         "/v1/human/status",
	"/api/access/presets":          "/v1/access/presets",
	"/api/fused":                   "/v1/fused",
	"/api/settings/domains":        "/v1/domains",
	"/api/settings/secrets":        "/v1/secrets",
	"/api/settings/doctor":         "/v1/doctor",
}

// domainDetailRoute maps one canonical identifier to its named read endpoint.
func domainDetailRoute(r *http.Request, parts []string) (string, error) {
	name := url.PathEscape(parts[2])
	// Tunnel status contains no connector credential and never opens a transport.
	if parts[1] == "tunnels" && len(parts) == 3 {
		return "/v1/tunnels/" + name, nil
	}
	// Workflow run metadata and bounded step history never release private result blobs directly.
	if parts[1] == "workflows" {
		if len(parts) == 3 {
			return "/v1/workflow-runs/" + name, nil
		}
		if len(parts) == 4 && parts[3] == "history" {
			return workflowHistoryPath(r, name)
		}
	}
	// Memory grant inventory exposes grant metadata only, never credentials.
	if parts[1] == "memory" && len(parts) == 4 && parts[3] == "grants" {
		return "/v1/memory/" + name + "/grants", nil
	}
	// Named resource views may inspect one resource or its already-redacted diagnostic tail.
	if parts[1] == "resources" {
		// Individual detail pages can request runtime status without probing the entire inventory.
		if len(parts) == 3 {
			return "/v1/resources/" + name, nil
		}
		// Log retrieval remains bound to that exact resource identity.
		if len(parts) == 4 && parts[3] == "logs" {
			return "/v1/resources/" + name + "/logs", nil
		}
	}
	// An enrolled host's state can only be read through the controller's existing fleet authority.
	if parts[1] == "hosts" && len(parts) == 3 {
		return "/v1/hosts/" + name + "/proxy/host-state", nil
	}
	// Named swarm views inspect group metadata and member apps without exposing secrets.
	if parts[1] == "swarms" {
		if len(parts) == 3 {
			return "/v1/swarms/" + name, nil
		}
		if len(parts) == 4 && parts[3] == "apps" {
			return "/v1/swarms/" + name + "/apps", nil
		}
	}
	// Recovery detail views inspect receipts, never backup contents or an export operation.
	if parts[1] == "recovery" && len(parts) == 3 {
		return "/v1/recovery-jobs/" + name, nil
	}
	return "", model.Err("NOT_FOUND", "Dashboard read endpoint not found")
}

// workflowHistoryPath validates an optional numeric pagination cursor for durable workflow history.
func workflowHistoryPath(r *http.Request, id string) (string, error) {
	query := url.Values{}
	if err := historyNumber(r.URL.Query(), query, "after", 0, 1<<63-1); err != nil {
		return "", err
	}
	if len(query) == 0 {
		return "/v1/workflow-runs/" + id + "/history", nil
	}
	return "/v1/workflow-runs/" + id + "/history?" + query.Encode(), nil
}

// dashboardCollections are static embedded shell routes, independent of upstream authority.
var dashboardCollections = map[string]bool{"logs": true, "overview": true, "deployments": true, "operations": true, "observability": true, "resources": true, "hosts": true, "recovery": true, "access": true, "settings": true, "workflows": true, "functions": true, "swarms": true, "secrets": true}

// dashboardDetails limits deep links to typed entities with canonical identifiers.
var dashboardDetails = map[string]bool{"tunnels": true, "deployments": true, "operations": true, "resources": true, "hosts": true, "recovery": true, "workflows": true, "swarms": true}
