package config

import (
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
		if len(a.Invites) != 0 || a.SessionTTL != "" {
			return p, invalid("access.invites and access.sessionTTL require access.mode: invite")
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
	routed := model.EndpointProjects(p)
	if len(routed) == 0 {
		return p, invalid("access.mode: invite requires a routed endpoint")
	}
	// The edge redirect to a sign-in page is only meaningful for browser HTTP routes.
	for _, endpoint := range routed {
		if endpoint.Endpoint == nil {
			continue
		}
		if model.HasTrafficPolicy(endpoint.Endpoint) || endpoint.Endpoint.GRPC != nil {
			return p, invalid("access.mode: invite is not supported on endpoints with traffic policies or gRPC")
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
