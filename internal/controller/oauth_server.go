package controller

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"hostlier/internal/model"
)

const (
	oauthAccessTokenTTL  = time.Hour
	oauthRefreshTokenTTL = 30 * 24 * time.Hour
)

// OAuthClient persists a registered OAuth 2.0 agent client (only a verifier of any client secret).
type OAuthClient struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	RedirectURIs []string `json:"redirectUris"`
	AuthMethod   string   `json:"authMethod"`
	SecretHash   string   `json:"secretHash,omitempty"`
	CreatedAt    int64    `json:"createdAt"`
	Revoked      bool     `json:"revoked"`
	SourceIP     string   `json:"-"`
}

// OAuthToken binds hashed OAuth bearer/refresh tokens to a controller Client and Authorization grant.
type OAuthToken struct {
	ID               string `json:"id"`
	OAuthClientID    string `json:"oauthClientId"`
	ClientID         string `json:"clientId"`
	GrantID          string `json:"grantId"`
	AccessHash       string `json:"accessHash"`
	RefreshHash      string `json:"refreshHash,omitempty"`
	AccessExpiresAt  int64  `json:"accessExpiresAt"`
	RefreshExpiresAt int64  `json:"refreshExpiresAt"`
	Scope            string `json:"scope,omitempty"`
	Revoked          bool   `json:"revoked"`
}

// oauthAuthRequest holds one short-lived authorization-code ceremony in memory until redeemed or expired.
type oauthAuthRequest struct {
	ID            string
	ClientID      string
	ClientName    string
	RedirectURI   string
	CodeChallenge string
	Scope         string
	State         string
	CodeHash      string
	Approved      bool
	Issuer        string
	GrantedScope  deploymentScope
	ExpiresAt     time.Time
	SourceIP      string
}

// serveOAuthPublic serves OAuth 2.0 discovery, RFC 7591 registration, authorization, token, and revocation routes.
func (c *Controller) serveOAuthPublic(w http.ResponseWriter, r *http.Request) bool {
	switch r.URL.Path {
	case "/.well-known/oauth-authorization-server":
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return true
		}
		c.serveOAuthMetadata(w)
		return true
	case "/.well-known/oauth-protected-resource":
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return true
		}
		c.serveOAuthProtectedResource(w)
		return true
	case "/oauth/authorize":
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return true
		}
		c.serveOAuthAuthorize(w, r)
		return true
	case "/v1/oauth/register":
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return true
		}
		c.serveOAuthRegister(w, r)
		return true
	case "/v1/oauth/token":
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return true
		}
		c.serveOAuthToken(w, r)
		return true
	case "/v1/oauth/revoke":
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return true
		}
		c.serveOAuthRevoke(w, r)
		return true
	}
	return false
}

func oauthWriteJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func oauthWriteError(w http.ResponseWriter, status int, code, description string) {
	oauthWriteJSON(w, status, map[string]string{"error": code, "error_description": description})
}

func (c *Controller) serveOAuthMetadata(w http.ResponseWriter) {
	c.mu.Lock()
	origin := c.publicOrigin()
	c.mu.Unlock()
	scopes := make([]string, 0, len(model.PermissionPresets)+len(model.AllPermissions))
	for _, p := range model.PermissionPresets {
		if p.Name != "fleet-admin" {
			scopes = append(scopes, p.Name)
		}
	}
	scopes = append(scopes, model.AllPermissions...)
	oauthWriteJSON(w, http.StatusOK, map[string]any{
		"issuer":                                origin,
		"authorization_endpoint":                origin + "/oauth/authorize",
		"token_endpoint":                        origin + "/v1/oauth/token",
		"registration_endpoint":                 origin + "/v1/oauth/register",
		"revocation_endpoint":                   origin + "/v1/oauth/revoke",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none", "client_secret_post", "client_secret_basic"},
		"scopes_supported":                      scopes,
	})
}

func (c *Controller) serveOAuthProtectedResource(w http.ResponseWriter) {
	c.mu.Lock()
	origin := c.publicOrigin()
	c.mu.Unlock()
	oauthWriteJSON(w, http.StatusOK, map[string]any{
		"resource":                 origin,
		"authorization_servers":    []string{origin},
		"bearer_methods_supported": []string{"header"},
	})
}

// validOAuthRedirectURI accepts HTTPS callbacks or literal loopback callbacks for local agents.
func validOAuthRedirectURI(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	if u.Scheme == "http" {
		h := u.Hostname()
		return h == "127.0.0.1" || h == "localhost" || h == "::1"
	}
	return false
}

// serveOAuthRegister implements RFC 7591 dynamic client registration with strict URI validation.
func (c *Controller) serveOAuthRegister(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16384)
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		oauthWriteError(w, http.StatusBadRequest, "invalid_client_metadata", "Could not read client registration request")
		return
	}
	// RFC 7591 clients routinely include optional standard metadata fields (grant_types, client_uri, software_id, etc.).
	var input struct {
		ClientName              string   `json:"client_name"`
		RedirectURIs            []string `json:"redirect_uris"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
	}
	if err := json.Unmarshal(rawBody, &input); err != nil {
		oauthWriteError(w, http.StatusBadRequest, "invalid_client_metadata", "Malformed client registration request")
		return
	}
	for _, gt := range input.GrantTypes {
		if gt != "authorization_code" && gt != "refresh_token" {
			oauthWriteError(w, http.StatusBadRequest, "invalid_client_metadata", "Unsupported grant_type: "+gt)
			return
		}
	}
	for _, rt := range input.ResponseTypes {
		if rt != "code" {
			oauthWriteError(w, http.StatusBadRequest, "invalid_client_metadata", "Unsupported response_type: "+rt)
			return
		}
	}
	name := strings.TrimSpace(input.ClientName)
	if name == "" || len(name) > 100 || len(input.RedirectURIs) == 0 || len(input.RedirectURIs) > 5 {
		oauthWriteError(w, http.StatusBadRequest, "invalid_client_metadata", "Provide a client_name (1–100 chars) and 1–5 valid redirect_uris")
		return
	}
	for _, uri := range input.RedirectURIs {
		if !validOAuthRedirectURI(uri) {
			oauthWriteError(w, http.StatusBadRequest, "invalid_redirect_uri", "Redirect URIs must use HTTPS or loopback HTTP")
			return
		}
	}
	authMethod := input.TokenEndpointAuthMethod
	if authMethod == "" {
		authMethod = "none"
	}
	if authMethod != "none" && authMethod != "client_secret_post" && authMethod != "client_secret_basic" {
		oauthWriteError(w, http.StatusBadRequest, "invalid_client_metadata", "Unsupported token_endpoint_auth_method")
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.enrollmentRate(r, []string{"v1", "oauth", "register"}); err != nil {
		oauthWriteError(w, http.StatusTooManyRequests, "temporarily_unavailable", err.Error())
		return
	}
	if c.state.OAuthClients == nil {
		c.state.OAuthClients = map[string]*OAuthClient{}
	}
	sourceIP := clientSourceIP(r)
	if sourceIP != "" {
		perIPClients := 0
		for _, existing := range c.state.OAuthClients {
			if existing != nil && !existing.Revoked && existing.SourceIP == sourceIP {
				perIPClients++
			}
		}
		if perIPClients >= maxPendingPerIP {
			c.pruneOAuthClientsForIP(sourceIP)
			perIPClients = 0
			for _, existing := range c.state.OAuthClients {
				if existing != nil && !existing.Revoked && existing.SourceIP == sourceIP {
					perIPClients++
				}
			}
			if perIPClients >= maxPendingPerIP {
				oauthWriteError(w, http.StatusTooManyRequests, "temporarily_unavailable", "Too many OAuth clients registered from this address")
				return
			}
		}
	}
	if len(c.state.OAuthClients) >= 200 {
		c.pruneOAuthClients()
	}
	if len(c.state.OAuthClients) >= 200 {
		oauthWriteError(w, http.StatusTooManyRequests, "temporarily_unavailable", "Registered OAuth client limit reached")
		return
	}
	id := "hl_cid_" + random()[:24]
	clientSecret := ""
	secretHash := ""
	if authMethod == "client_secret_post" || authMethod == "client_secret_basic" {
		clientSecret = "hl_sec_" + random()
		secretHash = verifier(clientSecret)
	}
	rec := &OAuthClient{
		ID:           id,
		Name:         name,
		RedirectURIs: input.RedirectURIs,
		AuthMethod:   authMethod,
		SecretHash:   secretHash,
		CreatedAt:    c.opts.Now().UnixMilli(),
		SourceIP:     sourceIP,
	}
	c.state.OAuthClients[id] = rec
	// Do not increment c.state.Generation on unauthenticated client registration so
	// concurrent operator plans and passkey ceremonies cannot be aborted with STALE_PLAN.
	if err := c.store.Save(c.state); err != nil {
		delete(c.state.OAuthClients, id)
		oauthWriteError(w, http.StatusInternalServerError, "server_error", "Could not persist OAuth client")
		return
	}
	c.log("OAuth client registered: "+name+" ("+id+")", "", "info")
	resp := map[string]any{
		"client_id":                  id,
		"client_name":                name,
		"redirect_uris":              input.RedirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": authMethod,
	}
	if clientSecret != "" {
		resp["client_secret"] = clientSecret
	}
	oauthWriteJSON(w, http.StatusCreated, resp)
}

// serveOAuthAuthorize validates PKCE S256 parameters and redirects to the owner passkey consent page.
func (c *Controller) serveOAuthAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	responseType := q.Get("response_type")
	clientID := q.Get("client_id")
	redirectURI := q.Get("redirect_uri")
	challenge := q.Get("code_challenge")
	challengeMethod := q.Get("code_challenge_method")
	reqScope := strings.TrimSpace(q.Get("scope"))
	state := q.Get("state")

	if responseType != "code" || challengeMethod != "S256" || len(challenge) < 43 || len(challenge) > 128 || len(reqScope) > 512 || len(state) > 512 {
		oauthWriteError(w, http.StatusBadRequest, "invalid_request", "Requires response_type=code and PKCE S256 code_challenge")
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.enrollmentRate(r, []string{"oauth", "authorize"}); err != nil {
		oauthWriteError(w, http.StatusTooManyRequests, "temporarily_unavailable", err.Error())
		return
	}
	cl := c.state.OAuthClients[clientID]
	if cl == nil || cl.Revoked || !containsName(cl.RedirectURIs, redirectURI) {
		oauthWriteError(w, http.StatusBadRequest, "invalid_client", "Unknown client_id or unregistered redirect_uri")
		return
	}
	c.pruneAccess()
	if c.access.OAuthRequests == nil {
		c.access.OAuthRequests = map[string]*oauthAuthRequest{}
	}
	sourceIP := clientSourceIP(r)
	perIP := 0
	for _, existing := range c.access.OAuthRequests {
		if sourceIP != "" && existing.SourceIP == sourceIP {
			perIP++
		}
	}
	if len(c.access.OAuthRequests) >= 100 || perIP >= maxPendingPerIP {
		oauthWriteError(w, http.StatusTooManyRequests, "temporarily_unavailable", "Too many pending OAuth authorization requests")
		return
	}
	id := random()
	c.access.OAuthRequests[id] = &oauthAuthRequest{
		ID:            id,
		ClientID:      cl.ID,
		ClientName:    cl.Name,
		RedirectURI:   redirectURI,
		CodeChallenge: challenge,
		Scope:         reqScope,
		State:         state,
		SourceIP:      sourceIP,
		ExpiresAt:     c.opts.Now().Add(10 * time.Minute),
	}
	http.Redirect(w, r, "/connect?oauth="+url.QueryEscape(id), http.StatusFound)
}

func (c *Controller) liveOAuthRequest(id string) (*oauthAuthRequest, error) {
	req := c.access.OAuthRequests[id]
	if req == nil || !c.opts.Now().Before(req.ExpiresAt) {
		return nil, model.Err("INVALID_ENROLLMENT", "OAuth authorization request is unavailable or expired")
	}
	return req, nil
}

// oauthReview returns non-secret OAuth client facts for the browser passkey consent screen.
func (c *Controller) oauthReview(id string) (any, error) {
	req, err := c.liveOAuthRequest(id)
	if err != nil {
		return nil, err
	}
	suggested := ""
	for _, field := range strings.Fields(req.Scope) {
		if _, ok := model.PresetActions(field); ok {
			suggested = field
			break
		}
	}
	return map[string]any{
		"id":              req.ID,
		"clientId":        req.ClientID,
		"clientName":      req.ClientName,
		"redirectUri":     req.RedirectURI,
		"requestedScope":  req.Scope,
		"suggestedPreset": suggested,
		"expiresAt":       req.ExpiresAt.UnixMilli(),
		"approved":        req.Approved,
	}, nil
}

// beginPasskeyOAuth binds owner passkey verification to an exact OAuth request and reviewed scope.
func (c *Controller) beginPasskeyOAuth(r *http.Request) (any, error) {
	if err := c.browserOrigin(r); err != nil {
		return nil, err
	}
	var b scopedPairingRequest
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	if _, err := c.liveOAuthRequest(b.ID); err != nil {
		return nil, err
	}
	if err := c.validateDeploymentScope(b.Scope); err != nil {
		return nil, err
	}
	return c.beginPasskeyProof(browserCeremony{Kind: "oauth", PairID: b.ID, Scope: b.Scope, Generation: c.state.Generation})
}

// finishPasskeyOAuth verifies the passkey assertion and returns the one-time authorization redirect URL.
func (c *Controller) finishPasskeyOAuth(r *http.Request) (any, error) {
	v, err := c.takeBrowserCeremony(r, "oauth")
	if err != nil {
		return nil, err
	}
	if v.Generation != c.state.Generation {
		return nil, model.Err("STALE_PLAN", "Controller changed; review the OAuth scope again")
	}
	issuer, err := c.finishPasskeyProof(r, v)
	if err != nil {
		return nil, err
	}
	return c.issueOAuthCode(v.PairID, v.Scope, issuer)
}

// adminApproveOAuth allows protected local administration to approve an OAuth request directly.
func (c *Controller) adminApproveOAuth(r *http.Request) (any, error) {
	var b scopedPairingRequest
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	return c.issueOAuthCode(b.ID, b.Scope, "administrator:"+c.state.HumanRealm)
}

func (c *Controller) issueOAuthCode(id string, s deploymentScope, issuer string) (any, error) {
	req, err := c.liveOAuthRequest(id)
	if err != nil {
		return nil, err
	}
	if req.Approved {
		return nil, model.Err("INVALID_ENROLLMENT", "OAuth authorization code was already issued")
	}
	s, err = s.normalize()
	if err != nil {
		return nil, err
	}
	if err := c.validateDeploymentScope(s); err != nil {
		return nil, err
	}
	if !c.liveApprovalKey(issuer) {
		return nil, model.Err("UNAUTHORIZED", "Approver authority is no longer available")
	}
	code := "hl_code_" + random()
	req.CodeHash = verifier(code)
	req.Approved = true
	req.Issuer = issuer
	req.GrantedScope = s
	u, err := url.Parse(req.RedirectURI)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("code", code)
	if req.State != "" {
		q.Set("state", req.State)
	}
	u.RawQuery = q.Encode()
	c.log("OAuth authorization approved for "+req.ClientName+" ("+s.accessMode()+")", "", "info")
	return map[string]any{"redirectUrl": u.String(), "code": code, "state": req.State, "access": s.accessMode()}, nil
}

func decodeOAuthForm(r *http.Request) (map[string]string, error) {
	ct := r.Header.Get("Content-Type")
	out := map[string]string{}
	if strings.HasPrefix(ct, "application/json") {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, err
		}
		return out, nil
	}
	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	for k, vals := range r.PostForm {
		if len(vals) > 0 {
			out[k] = vals[0]
		}
	}
	return out, nil
}

// serveOAuthToken handles authorization_code (with mandatory PKCE S256) and rotating refresh_token grants.
func (c *Controller) serveOAuthToken(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16384)
	params, err := decodeOAuthForm(r)
	if err != nil {
		oauthWriteError(w, http.StatusBadRequest, "invalid_request", "Malformed token request")
		return
	}
	if basicID, basicSecret, ok := r.BasicAuth(); ok {
		if params["client_id"] == "" {
			params["client_id"] = basicID
		}
		if params["client_secret"] == "" {
			params["client_secret"] = basicSecret
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.enrollmentRate(r, []string{"v1", "oauth", "token"}); err != nil {
		oauthWriteError(w, http.StatusTooManyRequests, "temporarily_unavailable", err.Error())
		return
	}
	switch params["grant_type"] {
	case "authorization_code":
		c.oauthExchangeCode(w, params)
	case "refresh_token":
		c.oauthRefreshToken(w, params)
	default:
		oauthWriteError(w, http.StatusBadRequest, "unsupported_grant_type", "Use authorization_code or refresh_token")
	}
}

func (c *Controller) verifyOAuthClientAuth(cl *OAuthClient, clientSecret string) bool {
	if cl == nil || cl.Revoked {
		return false
	}
	if cl.AuthMethod == "client_secret_post" || cl.AuthMethod == "client_secret_basic" {
		return clientSecret != "" && subtle.ConstantTimeCompare([]byte(cl.SecretHash), []byte(verifier(clientSecret))) == 1
	}
	return true
}

func (c *Controller) pruneOAuthTokens() {
	cutoff := c.opts.Now().Add(-24 * time.Hour).UnixMilli()
	for id, tok := range c.state.OAuthTokens {
		if tok.Revoked || (tok.RefreshExpiresAt > 0 && tok.RefreshExpiresAt < cutoff) {
			delete(c.state.OAuthTokens, id)
		}
	}
}

func (c *Controller) oauthExchangeCode(w http.ResponseWriter, params map[string]string) {
	code := params["code"]
	clientID := params["client_id"]
	redirectURI := params["redirect_uri"]
	codeVerifier := params["code_verifier"]
	if code == "" || clientID == "" || redirectURI == "" || codeVerifier == "" {
		oauthWriteError(w, http.StatusBadRequest, "invalid_request", "Missing code, client_id, redirect_uri, or code_verifier")
		return
	}
	codeHash := verifier(code)
	var req *oauthAuthRequest
	for id, candidate := range c.access.OAuthRequests {
		if candidate.Approved && subtle.ConstantTimeCompare([]byte(candidate.CodeHash), []byte(codeHash)) == 1 {
			req = candidate
			delete(c.access.OAuthRequests, id)
			break
		}
	}
	if req == nil || !c.opts.Now().Before(req.ExpiresAt) {
		oauthWriteError(w, http.StatusBadRequest, "invalid_grant", "Authorization code is invalid or expired")
		return
	}
	cl := c.state.OAuthClients[clientID]
	if !c.verifyOAuthClientAuth(cl, params["client_secret"]) || req.ClientID != clientID || req.RedirectURI != redirectURI {
		oauthWriteError(w, http.StatusUnauthorized, "invalid_client", "Client authentication or redirect_uri mismatch")
		return
	}
	digest := sha256.Sum256([]byte(codeVerifier))
	if base64.RawURLEncoding.EncodeToString(digest[:]) != req.CodeChallenge {
		oauthWriteError(w, http.StatusBadRequest, "invalid_grant", "PKCE code_verifier mismatch")
		return
	}
	if !c.liveApprovalKey(req.Issuer) {
		oauthWriteError(w, http.StatusForbidden, "access_denied", "Approver authority is no longer available")
		return
	}
	s, err := req.GrantedScope.normalize()
	if err != nil || c.validateDeploymentScope(s) != nil {
		oauthWriteError(w, http.StatusBadRequest, "invalid_scope", "Granted scope is no longer valid")
		return
	}
	c.pruneOAuthTokens()
	if len(c.state.Clients) >= 1000 || len(c.state.Authorizations) >= 1000 || len(c.state.OAuthTokens) >= 1000 {
		oauthWriteError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "Controller client or authorization limit reached")
		return
	}
	deviceID, grantID, tokID := random(), random(), random()
	swarmID, err := c.authorizationSwarm("local", s.Swarm, deviceID)
	if err != nil {
		oauthWriteError(w, http.StatusBadRequest, "invalid_scope", err.Error())
		return
	}
	mode := s.accessMode()
	grantExpiresAt := c.authorizationExpiry(mode, s.DurationSeconds, s.NoExpiry)
	c.state.Clients[deviceID] = &Client{
		ID:              deviceID,
		Name:            req.ClientName,
		Type:            "oauth_agent",
		DeploymentGrant: grantID,
	}
	grant := &Authorization{
		SwarmID:        swarmID,
		ID:             grantID,
		Device:         deviceID,
		Host:           "local",
		Preset:         s.Preset,
		Apps:           s.Apps,
		Actions:        s.Actions,
		Secrets:        s.Secrets,
		CreateSecrets:  s.CreateSecrets,
		Scope:          mode,
		ExpiresAt:      grantExpiresAt,
		NoExpiry:       s.NoExpiry,
		MaxUses:        s.MaxUses,
		UnlimitedUses:  s.UnlimitedUses,
		KeyFingerprint: req.Issuer,
		AppPrefix:      s.AppPrefix,
		MaxApps:        s.MaxApps,
		RouteDomain:    s.RouteDomain,
		KeepApps:       s.KeepApps,
	}
	c.state.Authorizations[grantID] = grant
	accessToken := "hl_oauth_" + random()
	refreshToken := "hl_ref_" + random()
	now := c.opts.Now()
	accessExp := now.Add(oauthAccessTokenTTL).UnixMilli()
	refreshExp := now.Add(oauthRefreshTokenTTL).UnixMilli()
	if grantExpiresAt > 0 && grantExpiresAt < accessExp {
		accessExp = grantExpiresAt
	}
	if grantExpiresAt > 0 && grantExpiresAt < refreshExp {
		refreshExp = grantExpiresAt
	}
	if c.state.OAuthTokens == nil {
		c.state.OAuthTokens = map[string]*OAuthToken{}
	}
	grantedScopeStr := strings.Join(grant.Actions, " ")
	if grant.Scope == "all" {
		grantedScopeStr = "all"
	} else if grant.Preset != "" {
		grantedScopeStr = grant.Preset
	}
	c.state.OAuthTokens[tokID] = &OAuthToken{
		ID:               tokID,
		OAuthClientID:    cl.ID,
		ClientID:         deviceID,
		GrantID:          grantID,
		AccessHash:       verifier(accessToken),
		RefreshHash:      verifier(refreshToken),
		AccessExpiresAt:  accessExp,
		RefreshExpiresAt: refreshExp,
		Scope:            grantedScopeStr,
	}
	c.state.Generation++
	if err := c.store.Save(c.state); err != nil {
		delete(c.state.Clients, deviceID)
		delete(c.state.Authorizations, grantID)
		delete(c.state.OAuthTokens, tokID)
		c.state.Generation--
		oauthWriteError(w, http.StatusInternalServerError, "server_error", "Could not persist OAuth token")
		return
	}
	c.log("OAuth token issued for "+req.ClientName+" ("+grant.Scope+"): "+deviceID, "", "info")
	expiresIn := max(int64(0), (accessExp-now.UnixMilli())/1000)
	oauthWriteJSON(w, http.StatusOK, map[string]any{
		"access_token":  accessToken,
		"token_type":    "Bearer",
		"expires_in":    expiresIn,
		"refresh_token": refreshToken,
		"scope":         grantedScopeStr,
	})
}

func (c *Controller) oauthRefreshToken(w http.ResponseWriter, params map[string]string) {
	refresh := params["refresh_token"]
	clientID := params["client_id"]
	if refresh == "" || clientID == "" {
		oauthWriteError(w, http.StatusBadRequest, "invalid_request", "Missing refresh_token or client_id")
		return
	}
	cl := c.state.OAuthClients[clientID]
	if !c.verifyOAuthClientAuth(cl, params["client_secret"]) {
		oauthWriteError(w, http.StatusUnauthorized, "invalid_client", "Client authentication failed")
		return
	}
	hash := verifier(refresh)
	var tok *OAuthToken
	for _, candidate := range c.state.OAuthTokens {
		if !candidate.Revoked && candidate.OAuthClientID == clientID && subtle.ConstantTimeCompare([]byte(candidate.RefreshHash), []byte(hash)) == 1 {
			tok = candidate
			break
		}
	}
	now := c.opts.Now()
	if tok == nil || now.UnixMilli() >= tok.RefreshExpiresAt {
		oauthWriteError(w, http.StatusBadRequest, "invalid_grant", "Refresh token is invalid or expired")
		return
	}
	grant := c.state.Authorizations[tok.GrantID]
	if !c.authorizationLive(grant) {
		tok.Revoked = true
		_ = c.store.Save(c.state)
		oauthWriteError(w, http.StatusBadRequest, "invalid_grant", "Underlying authorization expired or revoked")
		return
	}
	nextAccess := "hl_oauth_" + random()
	nextRefresh := "hl_ref_" + random()
	accessExp := now.Add(oauthAccessTokenTTL).UnixMilli()
	if grant.ExpiresAt > 0 && grant.ExpiresAt < accessExp {
		accessExp = grant.ExpiresAt
	}
	prevAccess, prevRefresh, prevExp := tok.AccessHash, tok.RefreshHash, tok.AccessExpiresAt
	tok.AccessHash = verifier(nextAccess)
	tok.RefreshHash = verifier(nextRefresh)
	tok.AccessExpiresAt = accessExp
	c.state.Generation++
	if err := c.store.Save(c.state); err != nil {
		tok.AccessHash, tok.RefreshHash, tok.AccessExpiresAt = prevAccess, prevRefresh, prevExp
		c.state.Generation--
		oauthWriteError(w, http.StatusInternalServerError, "server_error", "Could not persist rotated token")
		return
	}
	expiresIn := max(int64(0), (accessExp-now.UnixMilli())/1000)
	oauthWriteJSON(w, http.StatusOK, map[string]any{
		"access_token":  nextAccess,
		"token_type":    "Bearer",
		"expires_in":    expiresIn,
		"refresh_token": nextRefresh,
		"scope":         tok.Scope,
	})
}

// pruneOAuthClientsForIP removes stale/unreferenced registrations created by the same source IP so one IP cannot evict other clients.
func (c *Controller) pruneOAuthClientsForIP(sourceIP string) {
	inUse := map[string]bool{}
	now := c.opts.Now().UnixMilli()
	for _, tok := range c.state.OAuthTokens {
		if !tok.Revoked && tok.RefreshExpiresAt > now {
			inUse[tok.OAuthClientID] = true
		}
	}
	nowTime := c.opts.Now()
	for _, req := range c.access.OAuthRequests {
		if nowTime.Before(req.ExpiresAt) {
			inUse[req.ClientID] = true
		}
	}
	for id, cl := range c.state.OAuthClients {
		if cl == nil || cl.SourceIP != sourceIP || inUse[id] {
			continue
		}
		delete(c.state.OAuthClients, id)
	}
}

// pruneOAuthClients removes revoked or stale unreferenced dynamic OAuth clients so the cap cannot be exhausted.
func (c *Controller) pruneOAuthClients() {
	inUse := map[string]bool{}
	now := c.opts.Now().UnixMilli()
	for _, tok := range c.state.OAuthTokens {
		if !tok.Revoked && tok.RefreshExpiresAt > now {
			inUse[tok.OAuthClientID] = true
		}
	}
	nowTime := c.opts.Now()
	for _, req := range c.access.OAuthRequests {
		if nowTime.Before(req.ExpiresAt) {
			inUse[req.ClientID] = true
		}
	}
	staleBefore := c.opts.Now().Add(-24 * time.Hour).UnixMilli()
	for id, cl := range c.state.OAuthClients {
		if inUse[id] {
			continue
		}
		if cl.Revoked || cl.CreatedAt < staleBefore {
			delete(c.state.OAuthClients, id)
		}
	}
	// If still at capacity after pruning revoked/stale clients, evict the oldest unreferenced registrations.
	for len(c.state.OAuthClients) >= 200 {
		oldestID := ""
		var oldestAt int64
		for id, cl := range c.state.OAuthClients {
			if inUse[id] {
				continue
			}
			if oldestID == "" || cl.CreatedAt < oldestAt {
				oldestID, oldestAt = id, cl.CreatedAt
			}
		}
		if oldestID == "" {
			break
		}
		delete(c.state.OAuthClients, oldestID)
	}
}

// serveOAuthRevoke implements RFC 7009 immediate revocation across OAuth token, Client, and Authorization.
func (c *Controller) serveOAuthRevoke(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	params, err := decodeOAuthForm(r)
	if err != nil {
		oauthWriteError(w, http.StatusBadRequest, "invalid_request", "Malformed revocation request")
		return
	}
	c.mu.Lock()
	if err := c.enrollmentRate(r, []string{"v1", "oauth", "revoke"}); err != nil {
		c.mu.Unlock()
		oauthWriteError(w, http.StatusTooManyRequests, "temporarily_unavailable", err.Error())
		return
	}
	raw := params["token"]
	if raw != "" {
		hash := verifier(raw)
		changed := false
		for _, tok := range c.state.OAuthTokens {
			if subtle.ConstantTimeCompare([]byte(tok.AccessHash), []byte(hash)) == 1 || subtle.ConstantTimeCompare([]byte(tok.RefreshHash), []byte(hash)) == 1 {
				if !tok.Revoked {
					tok.Revoked = true
					changed = true
				}
				if cl := c.state.Clients[tok.ClientID]; cl != nil && !cl.Revoked {
					cl.Revoked = true
					changed = true
				}
				if g := c.state.Authorizations[tok.GrantID]; g != nil && !g.Revoked {
					g.Revoked = true
					changed = true
				}
				if changed {
					c.log("OAuth token revoked: "+tok.ClientID, "", "warn")
				}
			}
		}
		if changed {
			c.state.Generation++
			_ = c.store.Save(c.state)
		}
	}
	c.mu.Unlock()
	oauthWriteJSON(w, http.StatusOK, map[string]bool{"revoked": true})
}

// authenticateOAuthBearer validates an OAuth 2.0 bearer token and enforces its bound authorization scope.
func (c *Controller) authenticateOAuthBearer(r *http.Request, token string) (string, error) {
	hash := verifier(token)
	now := c.opts.Now().UnixMilli()
	for _, tok := range c.state.OAuthTokens {
		if tok.Revoked || subtle.ConstantTimeCompare([]byte(tok.AccessHash), []byte(hash)) != 1 {
			continue
		}
		if now >= tok.AccessExpiresAt {
			return "", model.Err("UNAUTHORIZED", "OAuth access token expired")
		}
		oauthClient := c.state.OAuthClients[tok.OAuthClientID]
		if oauthClient == nil || oauthClient.Revoked {
			return "", model.Err("UNAUTHORIZED", "OAuth client revoked")
		}
		client := c.state.Clients[tok.ClientID]
		if client == nil || client.Revoked {
			return "", model.Err("UNAUTHORIZED", "OAuth credential revoked")
		}
		if err := c.checkScopedRoute(r, client); err != nil {
			return "", err
		}
		return client.ID, nil
	}
	return "", model.Err("UNAUTHORIZED", "Authentication required")
}
