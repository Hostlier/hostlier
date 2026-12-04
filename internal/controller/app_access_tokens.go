package controller

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"hostlier/internal/appaccess"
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
// Only routes recorded for the schedule's own app qualify, so a cron cannot unlock another app.
func (c *Controller) attachInternalAccess(req *http.Request, app string) bool {
	if c.appAccess == nil || app == "" {
		return false
	}
	settings, ok, err := c.store.AppAccess(app)
	if err != nil || !ok {
		return false
	}
	host := strings.ToLower(req.URL.Hostname())
	for _, route := range settings.Routes {
		if route.Host != host {
			continue
		}
		if route.Base == "/" || req.URL.Path == route.Base || strings.HasPrefix(req.URL.Path, strings.TrimSuffix(route.Base, "/")+"/") {
			req.Header.Set(appaccess.TokenHeader, c.appAccess.InternalCredential(app))
			return true
		}
	}
	return false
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
