package controller

import (
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"hostlier/internal/appaccess"
	"hostlier/internal/config"
	"hostlier/internal/emailauth"
	"hostlier/internal/model"
	"hostlier/internal/store"
)

// initializeAppAccess binds visitor sessions to a key derived from the persisted state key,
// so a controller restart does not sign every visitor out.
func (c *Controller) initializeAppAccess() {
	var sender emailauth.Sender
	if c.opts.EmailEnrollment != nil {
		sender = c.opts.EmailEnrollment.Sender
	}
	c.appAccess = appaccess.New(c.store, sender, c.store.DeriveKey("app-access-session-v1"))
	if c.opts.AppAccess != nil {
		c.appAccess.Configure(*c.opts.AppAccess)
		return
	}
	// Transitional: existing installs sent app sign-in mail through the enrollment sender.
	if sender != nil {
		log.Printf("app access: %s not configured; using the email enrollment sender. This fallback will be removed; configure app access email separately.", appaccess.DefaultConfigPath)
	}
}

// serveAppAccess answers edge checks and sign-in pages without the management lock,
// because the edge calls it on every request to an invite-only app.
func (c *Controller) serveAppAccess(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, appaccess.PathPrefix) {
		return false
	}
	if c.appAccess == nil {
		w.WriteHeader(http.StatusUnauthorized)
		return true
	}
	c.appAccess.ServeHTTP(w, r)
	return true
}

// checkAppAccessDelivery refuses invite-only deploys that could never sign anyone in,
// rather than publishing the app openly or locking it with no way in.
func (c *Controller) checkAppAccessDelivery(spec model.Project) error {
	if !model.InviteOnly(spec) {
		return nil
	}
	if c.appAccess == nil || c.appAccess.Sender == nil {
		return model.Err("ACCESS_EMAIL_UNAVAILABLE", "Invite-only access sends sign-in codes by email; configure email in "+appaccess.DefaultConfigPath+" (provider smtp, resend or plunk) before deploying "+spec.Name)
	}
	return nil
}

// recordAppAccess publishes the routes and seed invites before the edge starts calling the check.
func (c *Controller) recordAppAccess(spec model.Project) error {
	if !model.InviteOnly(spec) {
		return nil
	}
	if err := c.checkAppAccessDelivery(spec); err != nil {
		return err
	}
	routes, err := appAccessRoutes(spec)
	if err != nil {
		return err
	}
	settings := store.AppAccessSettings{SessionTTL: c.appSessionTTL(spec.Access), Routes: routes}
	return c.store.SetAppAccess(spec.Name, settings, spec.Access.Invites, c.opts.Now())
}

// appAccessRoutes lists every routed endpoint, primary first, exactly as the edge parses them.
func appAccessRoutes(spec model.Project) ([]store.AccessRoute, error) {
	primary := ""
	if parsed, err := config.ParseRoute(spec.Route, nil, ""); err == nil {
		primary = parsed.Key
	}
	routes := []store.AccessRoute{}
	seen := map[string]bool{}
	for _, project := range model.EndpointProjects(spec) {
		parsed, err := config.ParseRoute(project.Route, nil, "")
		if err != nil {
			return nil, err
		}
		if !seen[parsed.Key] {
			seen[parsed.Key] = true
			routes = append(routes, store.AccessRoute{Host: parsed.Hostname, Base: parsed.Path, Clients: model.AccessClients(spec, project)})
		}
	}
	sort.SliceStable(routes, func(i, j int) bool {
		a, b := routes[i].Host+routes[i].Base, routes[j].Host+routes[j].Base
		if (a == primary) != (b == primary) {
			return a == primary
		}
		return a < b
	})
	return routes, nil
}

// apiAppAccess manages invites live: GET lists, POST invites (optionally with a link), DELETE revokes.
func (c *Controller) apiAppAccess(r *http.Request, p []string, actor string) (any, error) {
	if r.Method == "GET" && len(p) == 2 {
		apps, err := c.store.AppAccessApps()
		return map[string]any{"apps": apps}, err
	}
	if len(p) >= 4 && p[3] == "tokens" {
		return c.apiAppAccessTokens(r, p, actor)
	}
	if len(p) == 6 && p[3] == "invites" && p[5] == "tokens" && (r.Method == "PUT" || r.Method == "DELETE") {
		return c.apiAppAccessTokenPermission(r, p)
	}
	if len(p) < 4 || p[3] != "invites" {
		return endpointNotFound()
	}
	app := p[2]
	settings, ok, err := c.store.AppAccess(app)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, model.Err("NOT_FOUND", "Application "+app+" has not been deployed with access.mode: invite")
	}
	switch {
	case matches(r, p, "GET", 4, "invites"):
		invites, err := c.store.AppAccessInvites(app)
		return map[string]any{"app": app, "invites": invites}, err
	case matches(r, p, "POST", 4, "invites"):
		var body struct {
			Email  string `json:"email"`
			Link   bool   `json:"link"`
			Tokens bool   `json:"tokens"`
		}
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		email, err := emailauth.Address(body.Email)
		if err != nil {
			return nil, model.Err("INVALID_EMAIL", "Invalid email address")
		}
		if err := c.store.InviteAppAccess(app, email, c.opts.Now()); err != nil {
			return nil, err
		}
		if body.Tokens {
			if _, err := c.store.SetAppAccessTokenPermission(app, email, true); err != nil {
				return nil, err
			}
		}
		c.log("Invited "+email+" to "+app, app, "info")
		result := map[string]any{"app": app, "email": email, "invited": true, "tokens": body.Tokens}
		if body.Link {
			token, expires, err := c.appAccess.NewLink(app, email)
			if err != nil {
				return nil, err
			}
			route := settings.Routes[0]
			result["link"] = "https://" + route.Host + strings.TrimSuffix(route.Base, "/") + appaccess.PathPrefix + "link?t=" + url.QueryEscape(token)
			result["linkExpiresAt"] = expires.UnixMilli()
		}
		return result, nil
	case r.Method == "DELETE" && len(p) == 5:
		email, err := emailauth.Address(p[4])
		if err != nil {
			return nil, model.Err("INVALID_EMAIL", "Invalid email address")
		}
		removed, err := c.store.RevokeAppAccess(app, email)
		if err != nil {
			return nil, err
		}
		c.log("Revoked "+email+" from "+app, app, "info")
		return map[string]any{"app": app, "email": email, "revoked": removed}, nil
	}
	return endpointNotFound()
}

// appSessionTTL prefers the app's own sessionTTL, then the controller default from app-access.yaml.
func (c *Controller) appSessionTTL(a *model.AccessPolicy) time.Duration {
	if a != nil && a.SessionTTL != "" {
		return config.AccessSessionTTL(a)
	}
	if c.appAccess != nil && c.appAccess.Settings.SessionTTL > 0 {
		return c.appAccess.Settings.SessionTTL
	}
	return config.AccessSessionTTL(a)
}
