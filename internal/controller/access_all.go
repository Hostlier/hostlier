package controller

import (
	"slices"
	"time"

	"hostlier/internal/model"
)

const (
	maxGrantDurationSeconds int64 = 365 * 24 * 3600
	maxGrantUses            int   = 10000
)

// allAccess treats only a completely empty permission selection (or explicit "all") as unrestricted.
func (s deploymentScope) allAccess() bool {
	return (s.Preset == "" || s.Preset == "all") && s.Swarm == "" && len(s.Actions) == 0 && len(s.Apps) == 0 && len(s.Secrets) == 0 && len(s.CreateSecrets) == 0 && s.DurationSeconds == 0 && s.MaxUses == 0 && !s.NoExpiry && !s.UnlimitedUses && s.AppPrefix == "" && s.MaxApps == 0 && s.RouteDomain == "" && !s.KeepApps
}

// normalize resolves an optional named preset into explicit permission actions idempotently.
func (s deploymentScope) normalize() (deploymentScope, error) {
	if s.Preset == "" {
		return s, nil
	}
	if s.Preset == "all" {
		if len(s.Actions) != 0 {
			return s, model.Err("INVALID_AUTHORIZATION", "Specify either a permission preset or explicit actions, not both")
		}
		return s, nil
	}
	actions, ok := model.PresetActions(s.Preset)
	if !ok {
		return s, model.Err("INVALID_AUTHORIZATION", "Unknown permission preset: "+s.Preset)
	}
	if len(s.Actions) != 0 && !slices.Equal(s.Actions, actions) {
		return s, model.Err("INVALID_AUTHORIZATION", "Specify either a permission preset or explicit actions, not both")
	}
	s.Actions = actions
	return s, nil
}

// accessMode persists unrestricted authority explicitly rather than inferring it from old grants.
func (s deploymentScope) accessMode() string {
	// Any supplied restriction keeps the existing deployment validation rules.
	if s.allAccess() {
		return "all"
	}
	if len(s.Actions) != 0 {
		return "actions"
	}
	return "deploy"
}

// validDurationAndUses enforces explicit expiry and usage bounds while keeping omitted zeros fail-closed.
func validDurationAndUses(seconds int64, noExpiry bool, maxUses int, unlimited bool) bool {
	if noExpiry {
		if seconds != 0 {
			return false
		}
	} else if seconds < 60 || seconds > maxGrantDurationSeconds {
		return false
	}
	if unlimited {
		if maxUses != 0 {
			return false
		}
	} else if maxUses < 1 || maxUses > maxGrantUses {
		return false
	}
	return true
}

// authorizationExpiry reserves zero expiry for unrestricted or explicitly non-expiring grants.
func (c *Controller) authorizationExpiry(mode string, seconds int64, noExpiry bool) int64 {
	// Unrestricted and explicitly non-expiring grants remain valid until revoked.
	if mode == "all" || noExpiry {
		return 0
	}
	return c.opts.Now().Add(time.Duration(seconds) * time.Second).UnixMilli()
}

// authorizationUnexpired never upgrades a legacy zero-expiry deployment grant.
func (c *Controller) authorizationUnexpired(g *Authorization) bool {
	return (g.Scope == "all" || g.NoExpiry) && g.ExpiresAt == 0 || g.ExpiresAt > c.opts.Now().UnixMilli()
}

// hasRemainingUse checks whether a grant still has capacity for another authorized operation.
func (g *Authorization) hasRemainingUse() bool {
	return g.Scope == "all" || g.UnlimitedUses || g.Uses < g.MaxUses
}

// applyAllAccessAuthorization retains the normal encrypted, device-bound execution receipt.
func (c *Controller) applyAllAccessAuthorization(a *HumanApproval) bool {
	// A single live grant must confer the entire administrative authority.
	for _, g := range c.state.Authorizations {
		// Never borrow another device's authority or bypass revocation.
		if g.Scope != "all" || g.Device != a.Actor || !c.authorizationLive(g) {
			continue
		}
		a.Status, a.Approver, a.CredentialID = "approved", g.KeyFingerprint, g.KeyFingerprint
		a.AuthorizationID, a.ApprovedAt = g.ID, c.opts.Now().UnixMilli()
		c.log("Request authorized by all-access grant: "+g.ID, "", "info")
		return true
	}
	return false
}

// canGrantAuthority accepts fresh owner approval or that owner's live administrative grant.
func (c *Controller) canGrantAuthority(a *HumanApproval) bool {
	// Local transport alone cannot invent an owner approval.
	if a == nil {
		return false
	}
	// Fresh passkey and hardware-key approval already passed independent verification.
	if a.AuthorizationID == "" {
		return true
	}
	g := c.state.Authorizations[a.AuthorizationID]
	return c.authorizationLive(g) && g.Scope == "all" && g.Device == a.Actor && g.KeyFingerprint == a.CredentialID
}
