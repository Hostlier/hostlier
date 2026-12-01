package controller

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"net/http"

	"hostlier/internal/deviceauth"
	"hostlier/internal/model"
)

// accessTokenRequest creates a one-step scoped API key or multi-device CLI credential.
type accessTokenRequest struct {
	Name            string   `json:"name"`
	Type            string   `json:"type,omitempty"`
	Preset          string   `json:"preset,omitempty"`
	Swarm           string   `json:"swarm,omitempty"`
	Apps            []string `json:"apps,omitempty"`
	Actions         []string `json:"actions,omitempty"`
	Secrets         []string `json:"secrets,omitempty"`
	CreateSecrets   []string `json:"createSecrets,omitempty"`
	DurationSeconds int64    `json:"durationSeconds"`
	NoExpiry        bool     `json:"noExpiry,omitempty"`
	MaxUses         int      `json:"maxUses"`
	UnlimitedUses   bool     `json:"unlimitedUses,omitempty"`
	AppPrefix       string   `json:"appPrefix,omitempty"`
	MaxApps         int      `json:"maxApps,omitempty"`
	RouteDomain     string   `json:"routeDomain,omitempty"`
	KeepApps        bool     `json:"keepApps,omitempty"`
}

// accessPresets returns the catalog of named permission presets and fine-grained capabilities.
func (c *Controller) accessPresets() any {
	return map[string]any{
		"presets":     model.PermissionPresets,
		"permissions": model.AllPermissions,
	}
}

// createAccessToken mints a signed device-v1 credential and bound authorization grant in one step.
func (c *Controller) createAccessToken(r *http.Request, actor string) (any, error) {
	approval, _ := r.Context().Value(humanExecutionKey{}).(*HumanApproval)
	issuer := "administrator:" + c.state.HumanRealm
	if actor != "local" {
		if !c.canGrantAuthority(approval) {
			return nil, model.Err("HUMAN_VERIFICATION", "Owner approval or an all-access credential is required to issue tokens")
		}
		issuer = approval.CredentialID
	}
	var input accessTokenRequest
	if err := decode(r, &input); err != nil {
		return nil, err
	}
	if required(input.Name) != nil || len(input.Name) > 100 {
		return nil, model.Err("INVALID_REQUEST", "A bounded token name is required")
	}
	clientType := input.Type
	if clientType == "" {
		clientType = "api_key"
	}
	if clientType != "api_key" && clientType != "cli" {
		return nil, model.Err("INVALID_REQUEST", "Token type must be api_key or cli")
	}
	scope := deploymentScope{
		Preset:          input.Preset,
		Swarm:           input.Swarm,
		Apps:            input.Apps,
		Actions:         input.Actions,
		Secrets:         input.Secrets,
		CreateSecrets:   input.CreateSecrets,
		DurationSeconds: input.DurationSeconds,
		NoExpiry:        input.NoExpiry,
		MaxUses:         input.MaxUses,
		UnlimitedUses:   input.UnlimitedUses,
		AppPrefix:       input.AppPrefix,
		MaxApps:         input.MaxApps,
		RouteDomain:     input.RouteDomain,
		KeepApps:        input.KeepApps,
	}
	var err error
	scope, err = scope.normalize()
	if err != nil {
		return nil, err
	}
	if err := c.validateDeploymentScope(scope); err != nil {
		return nil, err
	}
	if !c.liveApprovalKey(issuer) {
		return nil, model.Err("UNAUTHORIZED", "Approver authority is no longer available")
	}
	if len(c.state.Clients) >= 1000 || len(c.state.Authorizations) >= 1000 {
		return nil, model.Err("AUTHORIZATION_LIMIT", "Retained client or authorization limit reached")
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	id, rawToken, grantID := random(), random(), random()
	swarmID, err := c.authorizationSwarm("local", scope.Swarm, actor)
	if err != nil {
		return nil, err
	}
	mode := scope.accessMode()
	c.state.Clients[id] = &Client{
		ID:              id,
		Name:            input.Name,
		Type:            clientType,
		Verifier:        verifier(rawToken),
		PublicKey:       base64.RawStdEncoding.EncodeToString(public),
		DeploymentGrant: grantID,
	}
	grant := &Authorization{
		SwarmID:        swarmID,
		ID:             grantID,
		Device:         id,
		Host:           "local",
		Preset:         scope.Preset,
		Apps:           scope.Apps,
		Actions:        scope.Actions,
		Secrets:        scope.Secrets,
		CreateSecrets:  scope.CreateSecrets,
		Scope:          mode,
		ExpiresAt:      c.authorizationExpiry(mode, scope.DurationSeconds, scope.NoExpiry),
		NoExpiry:       scope.NoExpiry,
		MaxUses:        scope.MaxUses,
		UnlimitedUses:  scope.UnlimitedUses,
		KeyFingerprint: issuer,
		AppPrefix:      scope.AppPrefix,
		MaxApps:        scope.MaxApps,
		RouteDomain:    scope.RouteDomain,
		KeepApps:       scope.KeepApps,
	}
	c.state.Authorizations[grantID] = grant
	c.state.Generation++
	c.log("Access token issued ("+clientType+", "+grant.Scope+"): "+id, "", "info")
	return map[string]any{
		"clientId":      id,
		"grantId":       grantID,
		"name":          input.Name,
		"type":          clientType,
		"controllerUrl": c.publicOrigin(),
		"credential":    deviceauth.EncodeCredential(rawToken, private),
		"access":        grant.Scope,
		"preset":        grant.Preset,
		"actions":       grant.Actions,
		"apps":          grant.Apps,
		"swarm":         scope.Swarm,
		"appPrefix":     grant.AppPrefix,
		"expiresAt":     grant.ExpiresAt,
		"noExpiry":      grant.NoExpiry,
		"maxUses":       grant.MaxUses,
		"unlimitedUses": grant.UnlimitedUses,
	}, nil
}
