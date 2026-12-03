package controller

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"hostlier/internal/model"
	"hostlier/internal/store"
)

// Authorization grants one device bounded deployment authority after a fresh hardware signature.
type Authorization struct {
	SwarmID         string   `json:"swarmId,omitempty"`
	ID              string   `json:"id"`
	Device          string   `json:"device"`
	Host            string   `json:"host"`
	HostFingerprint string   `json:"hostFingerprint,omitempty"`
	Preset          string   `json:"preset,omitempty"`
	Apps            []string `json:"apps"`
	Actions         []string `json:"actions,omitempty"`
	Secrets         []string `json:"secrets,omitempty"`
	CreateSecrets   []string `json:"createSecrets,omitempty"`
	Scope           string   `json:"scope"`
	ExpiresAt       int64    `json:"expiresAt"`
	NoExpiry        bool     `json:"noExpiry,omitempty"`
	MaxUses         int      `json:"maxUses"`
	UnlimitedUses   bool     `json:"unlimitedUses,omitempty"`
	Uses            int      `json:"uses"`
	KeyFingerprint  string   `json:"keyFingerprint"`
	Revoked         bool     `json:"revoked"`
	AppPrefix       string   `json:"appPrefix,omitempty"`
	MaxApps         int      `json:"maxApps,omitempty"`
	RouteDomain     string   `json:"routeDomain,omitempty"`
	KeepApps        bool     `json:"keepApps,omitempty"`
	SandboxApps     []string `json:"sandboxApps,omitempty"`
	TornDown        bool     `json:"tornDown,omitempty"`
}

// humanExecutionKey carries independently verified provenance only inside the private dispatcher.
type humanExecutionKey struct{}

// authorizationRequest contains explicit scope and finite lifetime/usage bounds.
type authorizationRequest struct {
	Swarm           string   `json:"swarm,omitempty"`
	Device          string   `json:"device"`
	Host            string   `json:"host"`
	Preset          string   `json:"preset,omitempty"`
	Apps            []string `json:"apps"`
	Actions         []string `json:"actions,omitempty"`
	Secrets         []string `json:"secrets,omitempty"`
	CreateSecrets   []string `json:"createSecrets,omitempty"`
	Scope           string   `json:"scope"`
	DurationSeconds int64    `json:"durationSeconds"`
	NoExpiry        bool     `json:"noExpiry,omitempty"`
	MaxUses         int      `json:"maxUses"`
	UnlimitedUses   bool     `json:"unlimitedUses,omitempty"`
	AppPrefix       string   `json:"appPrefix,omitempty"`
	MaxApps         int      `json:"maxApps,omitempty"`
	RouteDomain     string   `json:"routeDomain,omitempty"`
	KeepApps        bool     `json:"keepApps,omitempty"`
}

// apiAuthorizations permits creation through owner approval or a live all-access credential.
func (c *Controller) apiAuthorizations(r *http.Request, p []string, actor string) (any, error) {
	// Apply this check before granting authority or advancing protocol state.
	if matches(r, p, "GET", 3, "self") {
		return map[string]any{"active": c.hasLiveAuthorization(actor), "clientId": actor}, nil
	}
	// Apply this check before granting authority or advancing protocol state.
	if matches(r, p, "GET", 2, "") {
		grants, err := collectionMap[*Authorization](r.Context(), c.store, "authorizations", store.CollectionQuery{})
		return map[string]any{"authorizations": grants}, err
	}
	// Apply this check before granting authority or advancing protocol state.
	if matches(r, p, "POST", 2, "") {
		return c.createAuthorization(r)
	}
	// Revoke only the retained grant named by an independently approved request.
	if matches(r, p, "POST", 4, "revoke") {
		// Propagate failure rather than continuing with incomplete or unverified state.
		if err := emptyBody(r); err != nil {
			return nil, err
		}
		grant := c.state.Authorizations[p[2]]
		// Apply this check before granting authority or advancing protocol state.
		if grant == nil {
			return endpointNotFound()
		}
		grant.Revoked = true
		c.state.Generation++
		c.log("Authorization revoked: "+grant.ID, "", "warn")
		return map[string]bool{"revoked": true}, nil
	}
	return endpointNotFound()
}

// createAuthorization records the approving hardware key so key revocation also revokes delegated authority.
func (c *Controller) createAuthorization(r *http.Request) (any, error) {
	approval, _ := r.Context().Value(humanExecutionKey{}).(*HumanApproval)
	// Restricted deployment windows cannot issue additional authority.
	if !c.canGrantAuthority(approval) {
		return nil, model.Err("HUMAN_VERIFICATION", "Owner approval or an all-access credential is required to grant authority")
	}
	var input authorizationRequest
	// Propagate failure rather than continuing with incomplete or unverified state.
	if err := decode(r, &input); err != nil {
		return nil, err
	}
	if input.Preset != "" {
		if len(input.Actions) != 0 {
			return nil, model.Err("INVALID_AUTHORIZATION", "Specify either a permission preset or explicit actions, not both")
		}
		actions, ok := model.PresetActions(input.Preset)
		if !ok {
			return nil, model.Err("INVALID_AUTHORIZATION", "Unknown permission preset: "+input.Preset)
		}
		input.Actions = actions
		if input.Scope == "" {
			input.Scope = "actions"
		}
	}
	// Propagate failure rather than continuing with incomplete or unverified state.
	if err := c.validateAuthorization(input); err != nil {
		return nil, err
	}
	// Evaluate each retained grant without expanding its signed scope.
	for id, old := range c.state.Authorizations {
		// Apply this check before granting authority or advancing protocol state.
		if old.ExpiresAt != 0 && old.ExpiresAt+int64(24*time.Hour/time.Millisecond) < c.opts.Now().UnixMilli() {
			delete(c.state.Authorizations, id)
		}
	}
	// Reject the request before side effects: Retained authorization limit reached.
	if len(c.state.Authorizations) >= 1000 {
		return nil, model.Err("AUTHORIZATION_LIMIT", "Retained authorization limit reached")
	}
	pin := ""
	// Keep protected local recovery authority separate from remote credentials.
	if input.Host != "local" {
		pin = c.state.Hosts[input.Host].Fingerprint
	}
	swarmID, err := c.authorizationSwarm(input.Host, input.Swarm, approval.Actor)
	if err != nil {
		return nil, err
	}
	if !c.canGrantAuthority(approval) {
		return nil, model.Err("HUMAN_VERIFICATION", "Grant issuer authority changed")
	}
	grant := &Authorization{SwarmID: swarmID, ID: random(), Device: input.Device, Host: input.Host, HostFingerprint: pin, Preset: input.Preset, Apps: input.Apps, Actions: input.Actions, Secrets: input.Secrets, CreateSecrets: input.CreateSecrets, Scope: input.Scope, ExpiresAt: c.authorizationExpiry(input.Scope, input.DurationSeconds, input.NoExpiry), NoExpiry: input.NoExpiry, MaxUses: input.MaxUses, UnlimitedUses: input.UnlimitedUses, KeyFingerprint: approval.CredentialID, AppPrefix: input.AppPrefix, MaxApps: input.MaxApps, RouteDomain: input.RouteDomain, KeepApps: input.KeepApps}
	c.state.Authorizations[grant.ID] = grant
	c.state.Generation++
	c.log("Bounded deployment authority granted: "+grant.ID, "", "info")
	return grant, nil
}

// validateAuthorization requires explicit device, host, application and finite authority limits.
func (c *Controller) validateAuthorization(input authorizationRequest) error {
	if input.Swarm != "" && (input.Scope != "actions" || !model.ValidSwarmName(input.Swarm)) {
		return model.Err("INVALID_AUTHORIZATION", "Named swarm selection requires action permissions and a valid swarm name")
	}
	device := c.state.Clients[input.Device]
	// Reject the request before side effects: Select an enrolled device with a bound public key.
	if device == nil || device.Revoked || device.PublicKey == "" {
		return model.Err("INVALID_AUTHORIZATION", "Select an enrolled device with a bound public key")
	}
	// Reject the request before side effects: Deployment authority requires 1–20 apps, 1–100 uses, and a duration from one minute to eight hours.
	if !validAuthorizationLimits(input) {
		return model.Err("INVALID_AUTHORIZATION", "Specify exact apps for deployment actions (or a deploy sandbox prefix), valid action names, 1–100 uses, and a duration from one minute to eight hours")
	}
	// Reject the request before side effects: Select local or an enrolled host.
	if err := c.validateAuthorizationHost(input.Host); err != nil {
		return err
	}
	// Require every referenced secret to fall inside the signed scope.
	for _, name := range append(append([]string{}, input.Apps...), input.Secrets...) {
		// Reject the request before side effects: Scope identifiers must be exact names without wildcards.
		if required(name) != nil || strings.ContainsAny(name, "*/\\") {
			return model.Err("INVALID_AUTHORIZATION", "Scope identifiers must be exact names without wildcards")
		}
	}
	// Sandbox windows carry their own name, capacity and route bounds.
	if err := validateSandboxRequest(input); err != nil {
		return err
	}
	return validateSecretCreationScope(deploymentScope{Secrets: input.Secrets, CreateSecrets: input.CreateSecrets})
}

// validateAuthorizationHost accepts the local runtime or an enrolled host.
func (c *Controller) validateAuthorizationHost(host string) error {
	// Remote windows require an enrolled host identity.
	if host != "local" {
		// Reject the request before side effects: Select local or an enrolled host.
		if _, ok := c.state.Hosts[host]; !ok {
			return model.Err("INVALID_AUTHORIZATION", "Select local or an enrolled host")
		}
	}
	return nil
}

// authorizationLive checks immediate revocation, expiry, device and approver-key authority.
func (c *Controller) authorizationLive(grant *Authorization) bool {
	// Fail closed when the required identity, scope or format does not match.
	if grant == nil || grant.Revoked || !c.authorizationUnexpired(grant) {
		return false
	}
	device := c.state.Clients[grant.Device]
	// Fail closed when the required identity, scope or format does not match.
	if device == nil || device.Revoked || !c.deviceEmailAllowed(device) {
		return false
	}
	return c.liveApprovalKey(grant.KeyFingerprint)
}

// applyAuthorization uses the approved all-access or bounded deployment grant.
func (c *Controller) applyAuthorization(a *HumanApproval, request humanRequest) {
	// Full authority still follows the retained approval and execution checks.
	if c.applyAllAccessAuthorization(a) || c.applyActionAuthorization(a, request) {
		return
	}
	// Creation grants cannot authorize updates or other secret operations.
	if c.applySecretCreationAuthorization(a) {
		return
	}
	// Sandbox windows may stop, start, restart or delete only the apps they created.
	if c.applySandboxAction(a, request) {
		return
	}
	plan, host, ok := c.scopedPlan(a, request)
	// Apply this check before granting authority or advancing protocol state.
	if !ok {
		return
	}
	// Evaluate each retained grant without expanding its signed scope.
	for _, grant := range c.state.Authorizations {
		// Apply this check before granting authority or advancing protocol state.
		if !c.grantMatches(grant, a.Actor, host, plan.Spec.Name) || !grantAllowsPlan(grant, plan, request) {
			continue
		}
		grant.Uses++
		c.claimSandboxApp(grant, plan.Spec.Name)
		c.approveWithGrant(a, grant)
		c.log("Deployment authorized by bounded grant: "+grant.ID, "", "info")
		return
	}
}

// grantAllowsPlan checks host pinning, secret exposure and sandbox routes for one plan.
func grantAllowsPlan(grant *Authorization, plan Plan, request humanRequest) bool {
	if plan.Spec.Kind == model.WorkflowKind && !(grant.Scope == "actions" && containsName(grant.Actions, model.WorkflowsRun)) {
		return false
	}
	if (plan.Spec.Kind == model.CronKind || len(plan.Spec.Cron) > 0 || ((plan.Spec.Kind == model.FunctionKind || plan.Spec.Kind == model.WorkflowKind) && plan.Spec.Schedule != "")) && !(grant.Scope == "actions" && containsName(grant.Actions, model.AppsCron)) {
		return false
	}
	if !grantSwarmMatches(grant, plan.SwarmID) {
		return false
	}
	// Legacy deploy windows cannot substitute for newly separated destructive capabilities.
	if grant.Scope == "deploy" && len(plan.RequiredActions) != 0 && !deployOnlyActions(plan.RequiredActions) {
		return false
	}
	// Remote hosts remain pinned to the enrolled identity.
	if request.Target != nil && grant.HostFingerprint != request.Target.Fingerprint {
		return false
	}
	allowed := append([]string{}, grantSecrets(grant, plan.Spec.Name)...)
	if grant.Scope == "actions" && containsName(grant.Actions, model.FusedDeploy) {
		allowed = appendFusedTokenSecrets(allowed, plan.Spec)
	}
	return allowedPlanSecrets(plan, allowed) && sandboxRoutesAllowed(grant, plan.Spec)
}

// appendFusedTokenSecrets admits native Fused runtime token secrets when fused.deploy is granted.
func appendFusedTokenSecrets(allowed []string, spec model.Project) []string {
	if spec.Fused != nil && spec.Fused.TokenSecret != "" {
		allowed = append(allowed, spec.Fused.TokenSecret)
	}
	for _, member := range spec.Sidecars {
		allowed = appendFusedTokenSecrets(allowed, member)
	}
	return allowed
}

// approveWithGrant records delegated approval provenance for later execution checks.
func (c *Controller) approveWithGrant(a *HumanApproval, grant *Authorization) {
	a.Status = "approved"
	a.Approver = grant.KeyFingerprint
	a.CredentialID = grant.KeyFingerprint
	a.AuthorizationID = grant.ID
	a.ApprovedAt = c.opts.Now().UnixMilli()
}

// planFromApproval extracts the retained plan from a plan-apply approval without filtering capabilities.
func (c *Controller) planFromApproval(a *HumanApproval, request humanRequest) (Plan, string, bool) {
	host, inner, isHost := model.FleetPath(request.Path)
	// Apply this check before granting authority or advancing protocol state.
	if !isHost {
		host = "local"
		inner = request.Path
	}
	parts := strings.Split(strings.Trim(inner, "/"), "/")
	// Apply this check before granting authority or advancing protocol state.
	if request.Method != "POST" || len(parts) != 4 || parts[1] != "plans" || parts[3] != "apply" {
		return Plan{}, host, false
	}
	var review struct {
		Plan Plan `json:"plan"`
	}
	// Apply this check before granting authority or advancing protocol state.
	if json.Unmarshal(a.Review, &review) != nil || review.Plan.ID == "" {
		return Plan{}, host, false
	}
	return review.Plan, host, true
}

// scopedPlan excludes database, workflow, dependency-provisioning and persistent-volume changes.
func (c *Controller) scopedPlan(a *HumanApproval, request humanRequest) (Plan, string, bool) {
	p, host, ok := c.planFromApproval(a, request)
	if !ok {
		return Plan{}, host, false
	}
	return p, host, statelessPlan(p)
}

// allowedPlanSecrets prevents a deployment window from exposing credentials outside its explicit scope.
func allowedPlanSecrets(plan Plan, allowed []string) bool {
	// Require every referenced secret to fall inside the signed scope.
	for _, ref := range plan.SecretRefs {
		// Fail closed when the required identity, scope or format does not match.
		if !containsName(allowed, ref.Name) {
			return false
		}
	}
	return true
}

// containsName performs exact identity matching with no glob or prefix expansion.
func containsName(values []string, name string) bool {
	// Validate each entry before accepting the complete collection.
	for _, value := range values {
		// Apply this check before granting authority or advancing protocol state.
		if value == name {
			return true
		}
	}
	return false
}

// hasLiveAuthorization is an advisory prompt hint; exact scope is enforced when proposing execution.
func (c *Controller) hasLiveAuthorization(actor string) bool {
	// Evaluate each retained grant without expanding its signed scope.
	for _, grant := range c.state.Authorizations {
		// Apply this check before granting authority or advancing protocol state.
		if grant.Device == actor && c.authorizationLive(grant) && grant.hasRemainingUse() {
			return true
		}
	}
	return false
}

// validAuthorizationLimits caps both the duration and the maximum damage of delegated authority.
func validAuthorizationLimits(input authorizationRequest) bool {
	if input.Scope == "actions" {
		return validActionLimits(input)
	}
	return !(len(input.Actions) != 0 || input.Scope != "deploy" || len(input.Apps) == 0 && input.AppPrefix == "" || len(input.Apps) > 20 || len(input.Secrets) > 20 || !validDurationAndUses(input.DurationSeconds, input.NoExpiry, input.MaxUses, input.UnlimitedUses))
}

// grantMatches checks immutable deployment scope and remaining capacity before reserving a use.
func (c *Controller) grantMatches(grant *Authorization, actor, host, app string) bool {
	return c.authorizationLive(grant) && grant.Scope == "deploy" && grant.Device == actor && grant.Host == host && grant.hasRemainingUse() && c.grantCanDeploy(grant, app)
}

// statelessPlan excludes provisioning or replacing data-bearing workloads from deployment windows.
func statelessPlan(p Plan) bool {
	return p.ID != "" && p.Kind == "" && p.Spec.Kind != model.WorkflowKind && len(p.Workflow) == 0 && len(p.Dependencies) == 0 && !model.HasVolumes(p.Spec) && len(p.Spec.Networks) == 0 && !p.StatefulSource
}

// planAllowedForActionGrant permits volumes or cron workloads only when the grant explicitly includes those permissions.
func (c *Controller) planAllowedForActionGrant(g *Authorization, p Plan) bool {
	if p.ID == "" || p.Kind != "" || len(p.Workflow) != 0 || len(p.Dependencies) != 0 || len(p.Spec.Networks) != 0 {
		return false
	}
	if p.Spec.Kind == model.WorkflowKind && !containsName(g.Actions, model.WorkflowsRun) {
		return false
	}
	if model.HasVolumes(p.Spec) && !containsName(g.Actions, model.AppsVolumes) {
		return false
	}
	if (p.Spec.Kind == model.CronKind || len(p.Spec.Cron) > 0 || ((p.Spec.Kind == model.FunctionKind || p.Spec.Kind == model.WorkflowKind) && p.Spec.Schedule != "")) && !containsName(g.Actions, model.AppsCron) {
		return false
	}
	if p.StatefulSource {
		app := c.state.Applications[p.Spec.Name]
		if app != nil && (len(app.Spec.Networks) > 0 || len(app.ResourceRefs) > 0 || app.Spec.Workflow != nil) {
			return false
		}
		if app != nil && model.HasVolumes(app.Spec) && !containsName(g.Actions, model.AppsVolumes) {
			return false
		}
		if c.hasServiceCrons(p.Spec.Name) && !containsName(g.Actions, model.AppsCron) {
			return false
		}
	}
	return true
}
