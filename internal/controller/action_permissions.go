package controller

import (
	"encoding/json"
	"net/http"
	"strings"

	"hostlier/internal/model"
	"hostlier/internal/workflowrun"
)

// validActionLimits accepts exact capabilities with explicit lifetime and use limits.
func validActionLimits(input authorizationRequest) bool {
	if len(input.Actions) == 0 || len(input.Actions) > 32 || len(input.Apps) > 20 || len(input.Secrets) > 20 || !validDurationAndUses(input.DurationSeconds, input.NoExpiry, input.MaxUses, input.UnlimitedUses) {
		return false
	}
	seen := map[string]bool{}
	for _, action := range input.Actions {
		if !model.ValidPermission(action) || seen[action] {
			return false
		}
		seen[action] = true
		if action == model.SwarmsManage && (len(input.Apps) != 0 || input.AppPrefix != "") {
			return false
		}
		if appTargetRequiredAction(action) && len(input.Apps) == 0 && input.Swarm == "" && input.AppPrefix == "" {
			return false
		}
		if strings.HasPrefix(action, "servers.") && (input.Host != "local" || input.Swarm != "") {
			return false
		}
		if (action == model.FusedRead || action == model.FusedDeploy || action == model.WorkflowsRun) && input.Host != "local" {
			return false
		}
	}
	return true
}

// appTargetRequiredAction identifies mutations that must target exact apps, a swarm, or a sandbox prefix.
func appTargetRequiredAction(action string) bool {
	if action == model.AppsRead {
		return false
	}
	return strings.HasPrefix(action, "apps.") || strings.HasPrefix(action, "sidecars.")
}

// deploymentActions records semantic changes in the immutable plan, including indirect removals.
func deploymentActions(action string, spec model.Project, prior *Application) []string {
	permission := model.AppsDeploy
	switch action {
	case "rollback":
		permission = model.AppsRollback
	case "scale":
		permission = model.AppsScale
	}
	actions := []string{permission}
	if model.DesiredReplicas(spec) == 0 {
		actions = append(actions, model.AppsStop)
	}
	if model.HasVolumes(spec) {
		actions = append(actions, model.AppsVolumes)
	}
	if spec.Kind == model.CronKind || len(spec.Cron) > 0 || ((spec.Kind == model.FunctionKind || spec.Kind == model.WorkflowKind) && spec.Schedule != "") {
		actions = append(actions, model.AppsCron)
	}
	if spec.Kind == model.WorkflowKind || model.HasWorkflowCron(spec) {
		actions = append(actions, model.WorkflowsRun)
	}
	if prior != nil {
		for name := range prior.Spec.Sidecars {
			if _, retained := spec.Sidecars[name]; !retained {
				actions = append(actions, model.SidecarsRemove)
				break
			}
		}
	}
	return actions
}

// hasActions requires one grant to cover the complete change without combining partial authority.
func hasActions(g *Authorization, required []string) bool {
	if len(required) == 0 {
		return false
	}
	for _, action := range required {
		if !containsName(g.Actions, action) {
			return false
		}
	}
	return true
}

// actionIntent matches known mutations only; future APIs remain denied until explicitly mapped.
func (c *Controller) actionIntent(a *HumanApproval, request humanRequest) (string, string, []string, bool) {
	host, path, remote := model.FleetPath(request.Path)
	if !remote {
		host, path = "local", request.Path
	}
	p := strings.Split(strings.Trim(path, "/"), "/")
	if request.Method == "POST" && len(p) == 4 && p[1] == "plans" && p[3] == "apply" {
		plan, _, ok := c.planFromApproval(a, request)
		if !ok {
			return host, "", nil, false
		}
		return host, plan.Spec.Name, plan.RequiredActions, true
	}
	if request.Method == "POST" && len(p) == 4 && p[1] == "apps" && p[3] == "action" {
		var body actionRequest
		if json.Unmarshal(request.Body, &body) != nil || !validAction(body) {
			return host, "", nil, false
		}
		action := "apps." + body.Action
		if body.Action == "delete" {
			action = model.AppsRemove
		}
		actions := []string{action}
		if body.Purge {
			actions = append(actions, model.AppsPurge)
		}
		return host, p[2], actions, true
	}
	if request.Method == "POST" && len(p) >= 4 && p[1] == "apps" && p[3] == "cron" {
		if job, ok := cronActionPath(p); ok {
			actions := []string{model.AppsCron}
			var body cronActionRequest
			if json.Unmarshal(request.Body, &body) == nil && body.Action == "run" {
				isWorkflowCron := false
				if !remote {
					if spec, exists := cronSpec(c.state.Applications[p[2]], job); exists && model.CronWorkflowTarget(spec) != nil {
						isWorkflowCron = true
					}
				} else {
					var review struct {
						Workflow map[string]any `json:"workflow"`
					}
					if json.Unmarshal(a.Review, &review) == nil && len(review.Workflow) > 0 {
						isWorkflowCron = true
					}
				}
				if isWorkflowCron {
					if remote {
						return host, "", nil, false
					}
					actions = append(actions, model.WorkflowsRun)
				}
			}
			return host, p[2], actions, true
		}
	}
	if request.Method == "POST" && len(p) >= 4 && p[1] == "apps" && (p[3] == "backups" || p[3] == "volumes") {
		actions := []string{model.AppsBackups}
		if p[3] == "volumes" && len(p) == 6 && p[5] == "backup" && len(request.Body) > 0 {
			var vb struct {
				Stop bool `json:"stop"`
			}
			if json.Unmarshal(request.Body, &vb) == nil && vb.Stop {
				actions = append(actions, model.AppsStop, model.AppsStart)
			}
		}
		return host, p[2], actions, true
	}
	if len(p) >= 2 && p[1] == "swarms" && (request.Method == "POST" || request.Method == "DELETE") {
		return host, "", []string{model.SwarmsManage}, true
	}
	if !remote {
		if request.Method == "POST" && (path == "/v1/hosts" || len(p) == 4 && p[1] == "fleet-joins" && p[3] == "approve") {
			return host, "", []string{model.ServersAdd}, true
		}
		if request.Method == "DELETE" && len(p) == 3 && p[1] == "hosts" {
			return host, "", []string{model.ServersRemove}, true
		}
		if request.Method == "POST" && len(p) == 4 && p[1] == "fused" && (p[3] == "deploy" || p[3] == "token" || p[3] == "refresh" || p[3] == "connect") {
			return host, "", []string{model.FusedDeploy}, true
		}
		if request.Method == "POST" && len(p) >= 2 && p[1] == "workflow-runs" {
			return host, "", []string{model.WorkflowsRun}, true
		}
	}
	return host, "", nil, false
}

// actionGrantAllows checks exact host, app, secret and capability boundaries for a retained request.
func (c *Controller) actionGrantAllows(g *Authorization, a *HumanApproval, request humanRequest) bool {
	host, app, actions, ok := c.actionIntent(a, request)
	if !ok || g.Host != host || !hasActions(g, actions) || !c.actionAppSwarm(g, a, app) {
		return false
	}
	if request.Target != nil && g.HostFingerprint != request.Target.Fingerprint {
		return false
	}
	_, inner, remote := model.FleetPath(request.Path)
	if !remote {
		inner = request.Path
	}
	if strings.HasPrefix(inner, "/v1/swarms") {
		return actionSwarmRequest(g, a, request)
	}
	parts := strings.Split(strings.Trim(inner, "/"), "/")
	if len(parts) >= 4 && parts[1] == "apps" && (parts[3] == "backups" || parts[3] == "volumes") {
		if !grantCoversApp(g, app) {
			return false
		}
	}
	if request.Method == "POST" && inner == "/v1/workflow-runs" {
		return c.grantAllowsWorkflowStart(g, request.Body)
	}
	if plan, _, ok := c.planFromApproval(a, request); ok {
		return c.planAllowedForActionGrant(g, plan) && c.grantAllowsPlan(g, plan, request)
	}
	return true
}

// grantAllowsWorkflowStart prevents a workflows.run action grant from authorizing declared workflow
// infrastructure operations unless the same grant explicitly covers every requested action and target.
func (c *Controller) grantAllowsWorkflowStart(g *Authorization, body json.RawMessage) bool {
	var start workflowrun.Start
	if json.Unmarshal(body, &start) != nil {
		return false
	}
	if start.Infra == nil {
		return true
	}
	if workflowrun.ValidateInfraScope(start.Infra) != nil {
		return false
	}
	for _, op := range start.Infra.Operations {
		switch op {
		case "app-status":
			if !containsName(g.Actions, model.AppsRead) {
				return false
			}
		case "backup-app-database", "backup-volume", "restore-volume":
			if !containsName(g.Actions, model.AppsBackups) {
				return false
			}
		case "app-action":
			if !hasActions(g, []string{model.AppsStart, model.AppsStop, model.AppsRestart}) {
				return false
			}
		case "scale-app":
			if !hasActions(g, []string{model.AppsScale, model.AppsStop}) {
				return false
			}
		case "resource-status":
			if !containsName(g.Actions, model.AppsRead) {
				return false
			}
		case "backup-database":
			if !containsName(g.Actions, model.AppsBackups) {
				return false
			}
		default:
			return false
		}
	}
	for _, app := range start.Infra.Apps {
		if !grantSwarmApp(g, c.appSwarmID(app), app) {
			return false
		}
	}
	for _, resName := range start.Infra.Resources {
		res := c.state.Resources[resName]
		if res == nil || res.OwnerApplication == "" || !grantSwarmApp(g, c.appSwarmID(res.OwnerApplication), res.OwnerApplication) {
			return false
		}
	}
	return true
}

// applyActionAuthorization reserves one bounded use and retains the ordinary execution receipt.
func (c *Controller) applyActionAuthorization(a *HumanApproval, request humanRequest) bool {
	for _, g := range c.state.Authorizations {
		if g.Scope != "actions" || g.Device != a.Actor || !c.authorizationLive(g) || !g.hasRemainingUse() || !c.actionGrantAllows(g, a, request) {
			continue
		}
		g.Uses++
		if plan, _, ok := c.planFromApproval(a, request); ok {
			c.claimSandboxApp(g, plan.Spec.Name)
		}
		c.approveWithGrant(a, g)
		c.log("Request authorized by action grant: "+g.ID, "", "info")
		return true
	}
	return false
}

// validateActionExecution rechecks the retained policy against the original encrypted intent.
func (c *Controller) validateActionExecution(a *HumanApproval, g *Authorization) error {
	data, err := c.store.Decrypt(a.Payload)
	if err != nil {
		return err
	}
	var request humanRequest
	if json.Unmarshal([]byte(data), &request) != nil || !c.actionGrantAllows(g, a, request) {
		return model.Err("SCOPE_DENIED", "Request no longer has the required action permissions")
	}
	return nil
}

// canAddServer restricts join disclosure and approval to an authorized signed-in device.
func (c *Controller) canAddServer(actor string) bool {
	for _, g := range c.state.Authorizations {
		if g.Device == actor && c.authorizationLive(g) && (g.Scope == "all" || g.Scope == "actions" && g.Host == "local" && containsName(g.Actions, model.ServersAdd) && g.hasRemainingUse()) {
			return true
		}
	}
	return false
}

// actionGrantUnscoped reports whether an action grant has no explicit app, swarm or prefix narrowing.
func actionGrantUnscoped(g *Authorization) bool {
	return len(g.Apps) == 0 && g.SwarmID == "" && g.AppPrefix == ""
}

// actionRouteAllowed admits bounded preparation and reads, never direct remote mutation.
func (c *Controller) actionRouteAllowed(r *http.Request, actor string) bool {
	for _, g := range c.state.Authorizations {
		if g.Scope == "actions" && g.Device == actor && c.authorizationLive(g) && c.actionGrantRoute(r, g) {
			return true
		}
	}
	return false
}

// actionGrantRoute keeps receipt ownership and exact app selection across local and fleet paths.
func (c *Controller) actionGrantRoute(r *http.Request, g *Authorization) bool {
	path := r.URL.Path
	if path == "/v1/approvals" && r.Method == "POST" || path == "/v1/authorizations/self" && r.Method == "GET" || path == "/v1/host-state" && r.Method == "GET" {
		return true
	}
	p := strings.Split(strings.Trim(path, "/"), "/")
	if len(p) >= 3 && p[1] == "approvals" {
		return c.scopedApprovalRoute(r, p, g)
	}
	host, inner, remote := model.FleetPath(path)
	if !remote {
		host, inner = "local", path
	}
	if r.Method == "GET" && g.Host == "local" && (containsName(g.Actions, model.ServersAdd) || containsName(g.Actions, model.ServersRemove)) {
		if !remote && (path == "/v1/hosts" || path == "/v1/hosts/identity") || remote && inner == "/v1/host-state" {
			return true
		}
	}
	if host != g.Host || remote && c.state.Hosts[host].Fingerprint != g.HostFingerprint {
		return false
	}
	p = strings.Split(strings.Trim(inner, "/"), "/")
	if !remote && c.actionLocalReadRoute(r, g, p) {
		return true
	}
	if len(p) >= 2 && p[1] == "swarms" {
		return c.swarmReadRoute(r, g, p, remote)
	}
	if inner == "/v1/plans" && r.Method == "POST" && g.hasRemainingUse() {
		return c.actionPlanInput(r, g, remote)
	}
	if r.Method == "GET" && inner == "/v1/packages/platform" && containsName(g.Actions, model.AppsDeploy) {
		return true
	}
	if r.Method == "GET" && len(p) == 2 && p[1] == "apps" && containsName(g.Actions, model.AppsRead) {
		return true
	}
	// Admit scoped function listing and direct invocation when explicitly permitted.
	if len(p) >= 2 && p[1] == "functions" {
		return c.allowFunctionActionRoute(r, g, p)
	}
	if len(p) < 3 {
		return false
	}
	if p[1] == "fleet-joins" && !remote {
		return r.Method == "GET" && len(p) == 3 && containsName(g.Actions, model.ServersAdd) && g.hasRemainingUse()
	}
	if p[1] == "apps" {
		if len(p) >= 4 && (p[3] == "backups" || p[3] == "volumes") {
			return !remote && containsName(g.Actions, model.AppsBackups) && grantCoversApp(g, p[2]) && grantSwarmMatches(g, c.appSwarmID(p[2]))
		}
		return c.swarmAppReadRoute(r, p, g, remote)
	}
	if p[1] == "plans" {
		if remote {
			return r.Method == "GET" && len(p) == 3 && c.remotePlanRead(r, g, inner)
		}
		return c.scopedPlanRead(r, p, g)
	}
	if p[1] == "operations" {
		if remote {
			return r.Method == "GET" && (len(p) == 3 || len(p) == 4 && p[3] == "events") && c.actionRemoteReceipt(r, g, "/v1/operations/"+p[2])
		}
		return c.scopedOperationRoute(r, p, g)
	}
	return containsName(g.Actions, model.AppsDeploy) && scopedArtifactRoute(r, p)
}

// actionLocalReadRoute admits read-only monitoring, Fused and workflow routes granted explicitly.
func (c *Controller) actionLocalReadRoute(r *http.Request, g *Authorization, p []string) bool {
	if len(p) < 2 {
		return false
	}
	switch p[1] {
	case "status":
		return r.Method == "GET" && containsName(g.Actions, model.AppsRead) && actionGrantUnscoped(g)
	case "relays":
		return r.Method == "GET" && len(p) == 2 && (containsName(g.Actions, model.AppsRead) || containsName(g.Actions, model.ServersAdd) || containsName(g.Actions, model.ServersRemove)) && actionGrantUnscoped(g)
	case "logs":
		return r.Method == "GET" && len(p) == 2 && (containsName(g.Actions, model.AppsRead) || containsName(g.Actions, model.LogsRead)) && actionGrantUnscoped(g)
	case "telemetry":
		if r.Method != "GET" || r.URL.Path != "/v1/telemetry/history" {
			return false
		}
		sig := r.URL.Query().Get("signal")
		allowed := (sig == "metrics" && containsName(g.Actions, model.MetricsRead)) || (sig == "logs" && containsName(g.Actions, model.LogsRead))
		if !allowed {
			return false
		}
		if actionGrantUnscoped(g) {
			return true
		}
		app := r.URL.Query().Get("app")
		return app != "" && grantSwarmApp(g, c.appSwarmID(app), app)
	case "fused":
		if r.Method == "GET" && len(p) == 2 {
			return containsName(g.Actions, model.FusedRead) || containsName(g.Actions, model.FusedDeploy)
		}
		return r.Method == "POST" && len(p) == 4 && p[3] == "complete" && containsName(g.Actions, model.FusedDeploy) && g.hasRemainingUse()
	case "workflow-runs":
		return r.Method == "GET" && containsName(g.Actions, model.WorkflowsRun)
	}
	return false
}

// deployOnlyActions keeps legacy deployment windows from bypassing explicit lifecycle and removal permissions.
func deployOnlyActions(actions []string) bool {
	return len(actions) == 1 && actions[0] == model.AppsDeploy
}
