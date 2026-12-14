package controller

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"hostlier/internal/appaccess"
	"hostlier/internal/config"
	"hostlier/internal/emailauth"
	"hostlier/internal/model"
	"hostlier/internal/store"
)

// apiAppAccessTokens lets operators issue, list and revoke access tokens for any invitee.
// Mutations go through the same human-approval gate as every other non-GET management call.
func (c *Controller) apiAppAccessTokens(r *http.Request, p []string, actor string) (any, error) {
	app := p[2]
	if _, ok, err := c.store.AppAccess(app); err != nil {
		return nil, err
	} else if !ok {
		return nil, model.Err("NOT_FOUND", "Application "+app+" has not been deployed with access.mode: invite")
	}
	if c.appAccess == nil {
		return nil, model.Err("ACCESS_UNAVAILABLE", "App access is not initialized")
	}
	switch {
	case r.Method == "GET" && len(p) == 4:
		tokens, err := c.store.AppAccessTokens(app, "")
		return map[string]any{"app": app, "tokens": tokens}, err
	case r.Method == "POST" && len(p) == 4:
		var body struct {
			Email string `json:"email"`
			Name  string `json:"name"`
			TTL   string `json:"ttl"`
		}
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		email, err := emailauth.Address(body.Email)
		if err != nil {
			return nil, model.Err("INVALID_EMAIL", "Invalid email address")
		}
		ttl, err := appaccess.ParseTokenTTL(body.TTL)
		if err != nil {
			return nil, model.Err("INVALID_TTL", err.Error())
		}
		secret, record, err := c.appAccess.IssueToken(app, email, body.Name, ttl, "operator:"+actor)
		if errors.Is(err, store.ErrAccessTokenInvalid) {
			return nil, model.Err("NOT_INVITED", email+" is not invited to "+app)
		}
		if err != nil {
			return nil, model.Err("INVALID_TOKEN_REQUEST", err.Error())
		}
		// The secret is deliberately absent from the audit message.
		c.log("Issued access token "+record.ID+" for "+email+" on "+app, app, "info")
		return map[string]any{"app": app, "token": secret, "id": record.ID, "email": email, "name": record.Name, "expiresAt": record.ExpiresAt}, nil
	case r.Method == "DELETE" && len(p) == 5:
		id, err := url.PathUnescape(p[4])
		if err != nil || !strings.HasPrefix(id, "tok_") {
			return nil, model.Err("INVALID_TOKEN_ID", "Invalid token id")
		}
		removed, err := c.store.RevokeAppAccessToken(app, "", id)
		if err != nil {
			return nil, err
		}
		c.log("Revoked access token "+id+" on "+app, app, "info")
		return map[string]any{"app": app, "id": id, "revoked": removed}, nil
	}
	return endpointNotFound()
}

// apiAppAccessTokenPermission grants (PUT) or withdraws (DELETE) an invitee's self-service token right.
func (c *Controller) apiAppAccessTokenPermission(r *http.Request, p []string) (any, error) {
	app := p[2]
	email, err := emailauth.Address(p[4])
	if err != nil {
		return nil, model.Err("INVALID_EMAIL", "Invalid email address")
	}
	if err := emptyBody(r); err != nil {
		return nil, err
	}
	allowed := r.Method == "PUT"
	found, err := c.store.SetAppAccessTokenPermission(app, email, allowed)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, model.Err("NOT_INVITED", email+" is not invited to "+app)
	}
	verb := "Granted"
	if !allowed {
		verb = "Withdrew"
	}
	c.log(verb+" access token permission for "+email+" on "+app, app, "info")
	return map[string]any{"app": app, "email": email, "tokens": allowed}, nil
}

// attachInternalAccess lets a scheduled trigger reach its own invite-only app through the public edge.
// Only canonical HTTPS port-443 routes whose longest matching prefix belongs to the schedule's own app qualify.
func (c *Controller) attachInternalAccess(req *http.Request, app string) bool {
	if c.appAccess == nil || app == "" || req == nil || req.URL == nil {
		return false
	}
	if !strings.EqualFold(req.URL.Scheme, "https") {
		return false
	}
	if port := req.URL.Port(); port != "" && port != "443" {
		return false
	}
	if hasUnsafePathSegments(req.URL.Path) || (req.URL.RawPath != "" && hasUnsafePathSegments(req.URL.RawPath)) {
		return false
	}
	settings, ok, err := c.store.AppAccess(app)
	if err != nil || !ok {
		return false
	}
	host := strings.ToLower(req.URL.Hostname())
	ownLen := longestRouteMatchLen(settings.Routes, host, req.URL.Path)
	if ownLen == 0 {
		return false
	}
	// Reject if another invite-only app owns a strictly more specific (longer) prefix on the same host.
	if allApps, err := c.store.AppAccessApps(); err == nil {
		for _, other := range allApps {
			if other == app {
				continue
			}
			otherSettings, ok, err := c.store.AppAccess(other)
			if err != nil || !ok {
				continue
			}
			if otherLen := longestRouteMatchLen(otherSettings.Routes, host, req.URL.Path); otherLen >= ownLen {
				return false
			}
		}
	}
	// Also reject if any active non-invite-only application owns a more specific (or equal) prefix on the same host.
	if c.otherAppOwnsMoreSpecificRoute(app, host, req.URL.Path, ownLen) {
		return false
	}
	req.Header.Set(appaccess.TokenHeader, c.appAccess.InternalCredential(app))
	return true
}

func (c *Controller) otherAppOwnsMoreSpecificRoute(app, host, reqPath string, ownLen int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for name, other := range c.state.Applications {
		if name == app || other == nil || other.Status == "deleted" {
			continue
		}
		for _, proj := range model.EndpointProjects(other.Spec) {
			if proj.Route == "" {
				continue
			}
			parsed, err := config.ParseRoute(proj.Route, nil, "")
			if err != nil || !strings.EqualFold(parsed.Hostname, host) {
				continue
			}
			base := parsed.Path
			if base == "" {
				base = "/"
			}
			if base == "/" || reqPath == base || strings.HasPrefix(reqPath, strings.TrimSuffix(base, "/")+"/") {
				if len(base) >= ownLen {
					return true
				}
			}
		}
	}
	return false
}

func hasUnsafePathSegments(p string) bool {
	if strings.Contains(p, "\\") || strings.Contains(strings.ToLower(p), "%2e") || strings.Contains(strings.ToLower(p), "%2f") {
		return true
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

func longestRouteMatchLen(routes []store.AccessRoute, host, reqPath string) int {
	best := 0
	for _, route := range routes {
		if route.Host != host {
			continue
		}
		if route.Base == "/" || reqPath == route.Base || strings.HasPrefix(reqPath, strings.TrimSuffix(route.Base, "/")+"/") {
			if len(route.Base) > best {
				best = len(route.Base)
			}
		}
	}
	return best
}

// withoutInternalAccessOnRedirect keeps the internal credential from following a redirect to another target.
func withoutInternalAccessOnRedirect(client *http.Client) *http.Client {
	copied := *client
	previous := client.CheckRedirect
	copied.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		req.Header.Del(appaccess.TokenHeader)
		if previous != nil {
			return previous(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	return &copied
}
