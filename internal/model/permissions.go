package model

import "slices"

// Permission identifies one independently delegable controller capability.
// Swarm permissions govern grouping independently of workload mutation rights.
const (
	ServersAdd     = "servers.add"
	ServersRemove  = "servers.remove"
	SwarmsManage   = "swarms.manage"
	SwarmsView     = "swarms.view"
	AppsRead       = "apps.read"
	LogsRead       = "logs.read"
	MetricsRead    = "metrics.read"
	AppsDeploy     = "apps.deploy"
	AppsRollback   = "apps.rollback"
	AppsScale      = "apps.scale"
	AppsStart      = "apps.start"
	AppsStop       = "apps.stop"
	AppsRestart    = "apps.restart"
	AppsRemove     = "apps.remove"
	AppsPurge      = "apps.purge"
	AppsVolumes    = "apps.volumes"
	AppsCron       = "apps.cron"
	AppsBackups    = "apps.backups"
	SidecarsRemove = "sidecars.remove"
	WorkflowsRun   = "workflows.run"
	FusedRead      = "fused.read"
	FusedDeploy    = "fused.deploy"
)

// AllPermissions enumerates every valid fine-grained capability in canonical order.
var AllPermissions = []string{
	AppsRead, LogsRead, MetricsRead,
	AppsDeploy, AppsRollback, AppsScale, AppsStart, AppsStop, AppsRestart, AppsRemove, AppsPurge,
	AppsVolumes, AppsCron, AppsBackups, SidecarsRemove,
	WorkflowsRun,
	FusedRead, FusedDeploy,
	SwarmsView, SwarmsManage,
	ServersAdd, ServersRemove,
}

// PermissionPreset defines a named purpose bundle for simplified token and OAuth creation.
type PermissionPreset struct {
	Name        string   `json:"name"`
	Label       string   `json:"label"`
	Description string   `json:"description"`
	Actions     []string `json:"actions"`
}

// PermissionPresets provides curated least-privilege bundles for common devices and agents.
var PermissionPresets = []PermissionPreset{
	{
		Name:        "read-only",
		Label:       "Read-only monitor",
		Description: "Inspect app status, logs, metrics, swarms, and Fused status with zero write access.",
		Actions:     []string{AppsRead, LogsRead, MetricsRead, SwarmsView, FusedRead},
	},
	{
		Name:        "app-deployer",
		Label:       "App deployer",
		Description: "Deploy, restart, and monitor named stateless apps.",
		Actions:     []string{AppsDeploy, AppsRestart, AppsRead, LogsRead, MetricsRead},
	},
	{
		Name:        "fused-deployer",
		Label:       "Minion & Fused deployer",
		Description: "Deploy apps (including volumes, cron, and Fused bindings) using the controller's Fused account.",
		Actions:     []string{AppsDeploy, AppsVolumes, AppsCron, AppsRestart, AppsRead, LogsRead, MetricsRead, FusedRead, FusedDeploy},
	},
	{
		Name:        "swarm-operator",
		Label:       "Swarm operator",
		Description: "Deploy, scale, rollback, and control lifecycle for apps inside a swarm.",
		Actions:     []string{SwarmsView, AppsDeploy, AppsRollback, AppsScale, AppsStart, AppsStop, AppsRestart, AppsRead, LogsRead, MetricsRead},
	},
	{
		Name:        "sandbox-agent",
		Label:       "Sandbox agent",
		Description: "Create, deploy, restart, and remove apps inside an app-prefix sandbox.",
		Actions:     []string{AppsDeploy, AppsStart, AppsStop, AppsRestart, AppsRemove, AppsRead, LogsRead, MetricsRead},
	},
	{
		Name:        "fleet-admin",
		Label:       "Fleet admin",
		Description: "Enroll and revoke worker servers on this controller.",
		Actions:     []string{ServersAdd, ServersRemove},
	},
}

// PresetActions resolves a named preset into its copy of action permissions.
func PresetActions(name string) ([]string, bool) {
	for _, preset := range PermissionPresets {
		if preset.Name == name {
			return append([]string(nil), preset.Actions...), true
		}
	}
	return nil, false
}

// ValidPermission rejects unknown names and wildcard authority.
func ValidPermission(name string) bool {
	return slices.Contains(AllPermissions, name)
}
