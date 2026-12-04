package config

import (
	"slices"
	"sort"
	"time"

	"hostlier/internal/emailprotocol"
	"hostlier/internal/model"
)

// Session lifetimes are bounded so a forgotten setting cannot mint near-permanent cookies.
const (
	DefaultAccessSessionTTL = 168 * time.Hour
	minAccessSessionTTL     = 5 * time.Minute
	maxAccessSessionTTL     = 720 * time.Hour
	maxAccessInvites        = 500
)

// validateProjectAccess normalizes the optional visitor access block.
func validateProjectAccess(p model.Project) (model.Project, error) {
	if p.Access == nil {
		return p, nil
	}
	a := *p.Access
	switch a.Mode {
	case "public":
		// An explicit public block must render exactly like an absent one.
		if len(a.Invites) != 0 || a.SessionTTL != "" || len(a.Clients) != 0 {
			return p, invalid("access.invites, access.sessionTTL and access.clients require access.mode: invite")
		}
		p.Access = nil
		return p, nil
	case model.AccessInvite:
	default:
		return p, invalid("access.mode must be invite or public")
	}
	if len(a.Invites) > maxAccessInvites {
		return p, invalid("access.invites must list at most 500 addresses")
	}
	seen := map[string]bool{}
	invites := []string{}
	for _, raw := range a.Invites {
		address, err := emailprotocol.Address(raw)
		if err != nil {
			return p, invalid("access.invites contains an invalid email address")
		}
		if !seen[address] {
			seen[address] = true
			invites = append(invites, address)
		}
	}
	sort.Strings(invites)
	a.Invites = invites
	if a.SessionTTL != "" {
		ttl, err := time.ParseDuration(a.SessionTTL)
		if err != nil || ttl < minAccessSessionTTL || ttl > maxAccessSessionTTL {
			return p, invalid("access.sessionTTL must be a duration between 5m and 720h")
		}
	}
	clients, err := normalizeAccessClients(a.Clients)
	if err != nil {
		return p, err
	}
	a.Clients = clients
	if err := validateAccessKind(p, a); err != nil {
		return p, err
	}
	routed := model.EndpointProjects(p)
	if len(routed) == 0 {
		return p, invalid("access.mode: invite requires a routed endpoint")
	}
	scoped := p
	scoped.Access = &a
	for _, endpoint := range routed {
		endpoint.Access = &a
		if len(model.AccessClients(scoped, endpoint)) == 0 {
			return p, invalid("access.clients must include token for gRPC endpoints")
		}
	}
	p.Access = &a
	return p, nil
}

// AccessSessionTTL returns the validated session lifetime, applying the default.
func AccessSessionTTL(a *model.AccessPolicy) time.Duration {
	if a == nil || a.SessionTTL == "" {
		return DefaultAccessSessionTTL
	}
	ttl, err := time.ParseDuration(a.SessionTTL)
	if err != nil || ttl < minAccessSessionTTL || ttl > maxAccessSessionTTL {
		return DefaultAccessSessionTTL
	}
	return ttl
}

// normalizeAccessClients keeps a canonical order so identical intent renders identical edge config.
func normalizeAccessClients(raw []string) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	if len(raw) == 0 {
		return nil, invalid("access.clients must list browser, token or both")
	}
	seen := map[string]bool{}
	for _, client := range raw {
		if client != model.AccessClientBrowser && client != model.AccessClientToken {
			return nil, invalid("access.clients entries must be browser or token")
		}
		seen[client] = true
	}
	out := []string{}
	for _, client := range []string{model.AccessClientBrowser, model.AccessClientToken} {
		if seen[client] {
			out = append(out, client)
		}
	}
	return out, nil
}

// validateAccessKind rejects combinations the edge cannot enforce, so nothing is ever published open.
func validateAccessKind(p model.Project, a model.AccessPolicy) error {
	switch p.Kind {
	case "":
		return nil
	case model.FunctionKind:
		// HMAC already authenticates webhook senders, which cannot complete an email sign-in.
		if p.Auth != nil && p.Auth.Mode == "hmac" {
			return invalid("access cannot be combined with auth.mode: hmac; webhook senders cannot sign in")
		}
		if p.Auth != nil && p.Auth.Mode == "bearer" && len(a.Clients) != 0 && !slices.Contains(a.Clients, model.AccessClientToken) {
			return invalid("access with auth.mode: bearer requires access.clients to include token")
		}
		return nil
	case model.WorkflowKind:
		if p.API == nil {
			return invalid("access on kind: workflow requires api.route")
		}
		if p.API.Auth != nil && p.API.Auth.Mode == "hmac" {
			return invalid("access cannot be combined with api.auth.mode: hmac; webhook senders cannot sign in")
		}
		return nil
	}
	return invalid("access is not supported on kind: " + p.Kind)
}
