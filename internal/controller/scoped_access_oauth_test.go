package controller

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"hostlier/internal/client"
	"hostlier/internal/model"
)

func signedClientFor(t *testing.T, c *Controller, credential string) (*client.Client, func()) {
	t.Helper()
	api, err := client.New(client.Options{URL: "https://hostlier.example.com", Token: credential})
	if err != nil {
		t.Fatal(err)
	}
	api.HTTP = &http.Client{Transport: &fixtureTransport{handler: c.Handler()}}
	return api, func() {}
}

func bearerCall(t *testing.T, c *Controller, token, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var payload []byte
	if body != nil {
		payload, _ = json.Marshal(body)
	}
	req := httptest.NewRequest(method, "https://hostlier.example.com"+path, bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	c.Handler().ServeHTTP(w, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestAccessTokensPresetsAndBoundaries(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
	defer c.Close(t.Context())

	// Public presets catalog returns all named presets and permissions.
	req := httptest.NewRequest("GET", "https://hostlier.example.com/v1/access/presets", nil)
	w := httptest.NewRecorder()
	c.Handler().ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("expected 200 for presets, got %d: %s", w.Code, w.Body.String())
	}
	var presetsResp struct {
		Presets     []model.PermissionPreset `json:"presets"`
		Permissions []string                 `json:"permissions"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &presetsResp); err != nil || len(presetsResp.Presets) < 5 || len(presetsResp.Permissions) < 20 {
		t.Fatalf("unexpected presets response: %+v %v", presetsResp, err)
	}

	// Fail closed: omitting both durationSeconds & noExpiry is rejected.
	status, _ := call(t, c, true, "POST", "/v1/access/tokens", map[string]any{
		"name":   "bad-token",
		"preset": "read-only",
	}, "")
	if status == 200 {
		t.Fatalf("expected fail-closed rejection when expiry and uses are omitted")
	}

	// Conflicting preset + explicit actions must be rejected so stored preset labels never mislead.
	status, _ = call(t, c, true, "POST", "/v1/access/tokens", map[string]any{
		"name":          "conflicting-token",
		"preset":        "read-only",
		"actions":       []string{model.AppsDeploy},
		"apps":          []string{"demo"},
		"noExpiry":      true,
		"unlimitedUses": true,
	}, "")
	if status == 200 {
		t.Fatalf("expected rejection when both preset and explicit actions are supplied")
	}

	// Issue a read-only API key with explicit noExpiry + unlimitedUses.
	status, issued := call(t, c, true, "POST", "/v1/access/tokens", map[string]any{
		"name":          "monitor-sdk",
		"type":          "api_key",
		"preset":        "read-only",
		"noExpiry":      true,
		"unlimitedUses": true,
	}, "")
	if status != 200 {
		t.Fatalf("expected 200 issuing read-only token, got %d: %v", status, issued)
	}
	cred, _ := issued["credential"].(string)
	if !strings.HasPrefix(cred, "device-v1:") {
		t.Fatalf("expected device-v1 credential, got %q", cred)
	}

	// Read-only credential can read apps, status, fused status, and self identity via real device signing.
	api, closeAPI := signedClientFor(t, c, cred)
	defer closeAPI()
	for _, path := range []string{"/v1/authorizations/self", "/v1/apps", "/v1/status", "/v1/fused"} {
		var res map[string]any
		if err := api.Request(context.Background(), "GET", path, nil, &res); err != nil {
			t.Fatalf("read-only credential failed GET %s: %v", path, err)
		}
		if path == "/v1/authorizations/self" && res["clientId"] != issued["clientId"] {
			t.Fatalf("expected clientId %v in self response, got %v", issued["clientId"], res)
		}
	}

	// Read-only credential cannot escalate to creating tokens or changing Fused Engine URL.
	var denied map[string]any
	if err := api.Request(context.Background(), "POST", "/v1/approvals", map[string]any{
		"method": "PUT",
		"path":   "/v1/fused/config",
		"body":   map[string]any{"engineUrl": "https://evil.example.com"},
	}, &denied); err == nil {
		t.Fatalf("read-only credential should not be allowed to change Fused Engine URL")
	}
	if err := api.Request(context.Background(), "POST", "/v1/approvals", map[string]any{
		"method": "POST",
		"path":   "/v1/access/tokens",
		"body":   map[string]any{"name": "escalated"},
	}, &denied); err == nil {
		t.Fatalf("read-only credential should not be allowed to issue new tokens")
	}
}

func TestFusedEngineConfigIsAdminOnlyAndPersisted(t *testing.T) {
	dir := t.TempDir()
	c := newTestController(t, dir, &recordingRuntime{}, time.Now)

	// Default Engine URL is returned before any custom setting.
	st, res := call(t, c, true, "GET", "/v1/fused", nil, "")
	if st != 200 || res["engineUrl"] != defaultFusedEngineURL {
		t.Fatalf("expected default engineUrl %q, got %d %v", defaultFusedEngineURL, st, res)
	}

	// Issue a fused-deployer scoped token and confirm it CANNOT change controller Fused Engine URL.
	st, issued := call(t, c, true, "POST", "/v1/access/tokens", map[string]any{
		"name":            "minion-deployer",
		"preset":          "fused-deployer",
		"appPrefix":       "minion-",
		"maxApps":         3,
		"durationSeconds": 3600,
		"maxUses":         20,
	}, "")
	if st != 200 {
		t.Fatalf("failed to issue fused-deployer token: %d %v", st, issued)
	}
	fusedCred := issued["credential"].(string)
	fusedAPI, closeFused := signedClientFor(t, c, fusedCred)
	defer closeFused()
	var fusedRes map[string]any
	if err := fusedAPI.Request(context.Background(), "GET", "/v1/fused", nil, &fusedRes); err != nil {
		t.Fatalf("fused-deployer should be able to read /v1/fused: %v", err)
	}
	if err := fusedAPI.Request(context.Background(), "POST", "/v1/approvals", map[string]any{
		"method": "PUT",
		"path":   "/v1/fused/config",
		"body":   map[string]any{"engineUrl": "https://attacker.example.com"},
	}, &fusedRes); err == nil {
		t.Fatalf("scoped fused-deployer token must NOT be allowed to set Fused Engine URL")
	}
	// Scoped fused-deployer token also cannot override engineUrl during connect to hit an arbitrary host.
	var connectProposal map[string]any
	if err := fusedAPI.Request(context.Background(), "POST", "/v1/approvals", map[string]any{
		"method": "POST",
		"path":   "/v1/fused/default/connect",
		"body":   map[string]any{"engineUrl": "https://attacker.example.com"},
	}, &connectProposal); err == nil {
		if err := fusedAPI.Request(context.Background(), "POST", "/v1/approvals/"+connectProposal["id"].(string)+"/execute", map[string]any{}, &fusedRes); err == nil {
			t.Fatalf("scoped fused-deployer token must NOT be able to connect to an alternate Fused Engine URL")
		}
	}

	// Revoking the client also revokes its bound authorization grant.
	st, _ = call(t, c, true, "POST", "/v1/clients/"+issued["clientId"].(string)+"/revoke", map[string]any{}, "")
	if st != 200 {
		t.Fatalf("expected 200 revoking client, got %d", st)
	}
	if !c.state.Authorizations[issued["grantId"].(string)].Revoked {
		t.Fatalf("revoking client should also mark its bound authorization grant revoked")
	}

	// Non-HTTPS or path-bearing URL is rejected even for admin.
	st, _ = call(t, c, true, "PUT", "/v1/fused/config", map[string]any{"engineUrl": "http://insecure.example.com"}, "")
	if st == 200 {
		t.Fatalf("expected insecure HTTP Fused Engine URL to be rejected")
	}

	// Admin updates Fused Engine URL and it persists across controller restart.
	st, res = call(t, c, true, "PUT", "/v1/fused/config", map[string]any{"engineUrl": "https://fused.corp.example.com/"}, "")
	if st != 200 || res["engineUrl"] != "https://fused.corp.example.com" {
		t.Fatalf("admin Fused Engine URL update failed: %d %v", st, res)
	}
	c.Close(t.Context())

	c2 := newTestController(t, dir, &recordingRuntime{}, time.Now)
	defer c2.Close(t.Context())
	st, res = call(t, c2, true, "GET", "/v1/fused", nil, "")
	if st != 200 || res["engineUrl"] != "https://fused.corp.example.com" {
		t.Fatalf("Fused Engine URL did not persist across restart: %d %v", st, res)
	}
}

func TestOAuth2AgentFlowPKCERefreshAndRevoke(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
	defer c.Close(t.Context())

	// 1. Discovery metadata endpoints.
	for _, metaPath := range []string{"/.well-known/oauth-authorization-server", "/.well-known/oauth-protected-resource"} {
		req := httptest.NewRequest("GET", "https://hostlier.example.com"+metaPath, nil)
		w := httptest.NewRecorder()
		c.Handler().ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("metadata %s failed: %d %s", metaPath, w.Code, w.Body.String())
		}
	}

	// 2. Dynamic Client Registration rejects non-HTTPS non-loopback redirect URI.
	badReg := httptest.NewRequest("POST", "https://hostlier.example.com/v1/oauth/register", strings.NewReader(`{"client_name":"Bad","redirect_uris":["http://evil.example.com/cb"]}`))
	w := httptest.NewRecorder()
	c.Handler().ServeHTTP(w, badReg)
	if w.Code != 400 {
		t.Fatalf("expected 400 for non-HTTPS redirect URI, got %d", w.Code)
	}

	// Register a valid loopback agent client with standard RFC 7591 extra metadata fields.
	regBody := `{"client_name":"Coding Agent","redirect_uris":["http://127.0.0.1:43210/callback"],"grant_types":["authorization_code","refresh_token"],"response_types":["code"],"software_id":"hostlier-agent-test","client_uri":"https://agent.example.com"}`
	regReq := httptest.NewRequest("POST", "https://hostlier.example.com/v1/oauth/register", strings.NewReader(regBody))
	w = httptest.NewRecorder()
	c.Handler().ServeHTTP(w, regReq)
	if w.Code != 201 {
		t.Fatalf("expected 201 for client registration, got %d: %s", w.Code, w.Body.String())
	}
	var regResp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &regResp)
	clientID := regResp["client_id"].(string)

	// 3. Authorization endpoint with PKCE S256 redirects to /connect?oauth=ID.
	codeVerifier := "super-secret-pkce-verifier-string-at-least-43-characters-long"
	sum := sha256.Sum256([]byte(codeVerifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	authQuery := url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {"http://127.0.0.1:43210/callback"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"scope":                 {"read-only"},
		"state":                 {"xyz123"},
	}
	authReq := httptest.NewRequest("GET", "https://hostlier.example.com/oauth/authorize?"+authQuery.Encode(), nil)
	w = httptest.NewRecorder()
	c.Handler().ServeHTTP(w, authReq)
	if w.Code != http.StatusFound {
		t.Fatalf("expected 302 from /oauth/authorize, got %d: %s", w.Code, w.Body.String())
	}
	loc, _ := url.Parse(w.Header().Get("Location"))
	oauthReqID := loc.Query().Get("oauth")
	if loc.Path != "/connect" || oauthReqID == "" {
		t.Fatalf("unexpected authorize redirect: %s", w.Header().Get("Location"))
	}

	// Review endpoint exposes client metadata & suggestedPreset.
	revReq := httptest.NewRequest("GET", "https://hostlier.example.com/v1/access/oauth/review/"+oauthReqID, nil)
	w = httptest.NewRecorder()
	c.Handler().ServeHTTP(w, revReq)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"suggestedPreset":"read-only"`) {
		t.Fatalf("unexpected oauth review response: %d %s", w.Code, w.Body.String())
	}

	// Owner approves the OAuth request with read-only preset.
	st, approved := call(t, c, true, "POST", "/v1/access/oauth/approve", map[string]any{
		"id": oauthReqID,
		"scope": map[string]any{
			"preset":        "read-only",
			"noExpiry":      true,
			"unlimitedUses": true,
		},
	}, "")
	if st != 200 {
		t.Fatalf("failed to approve oauth request: %d %v", st, approved)
	}
	code := approved["code"].(string)

	// 4. Token exchange with valid PKCE verifier succeeds.
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {clientID},
		"redirect_uri":  {"http://127.0.0.1:43210/callback"},
		"code_verifier": {codeVerifier},
	}
	tokReq := httptest.NewRequest("POST", "https://hostlier.example.com/v1/oauth/token", strings.NewReader(form.Encode()))
	tokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	c.Handler().ServeHTTP(w, tokReq)
	if w.Code != 200 {
		t.Fatalf("token exchange failed: %d %s", w.Code, w.Body.String())
	}
	var tokResp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &tokResp)
	accessToken := tokResp["access_token"].(string)
	refreshToken := tokResp["refresh_token"].(string)
	if !strings.HasPrefix(accessToken, "hl_oauth_") || !strings.HasPrefix(refreshToken, "hl_ref_") {
		t.Fatalf("unexpected OAuth token prefixes: %v", tokResp)
	}

	// Replay of the authorization code fails.
	replayReq := httptest.NewRequest("POST", "https://hostlier.example.com/v1/oauth/token", strings.NewReader(form.Encode()))
	replayReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	c.Handler().ServeHTTP(w, replayReq)
	if w.Code != 400 {
		t.Fatalf("expected 400 on code replay, got %d", w.Code)
	}

	// 5. OAuth bearer token enforces scoped permissions.
	st, _ = bearerCall(t, c, accessToken, "GET", "/v1/apps", nil)
	if st != 200 {
		t.Fatalf("OAuth read-only bearer failed GET /v1/apps: %d", st)
	}
	st, _ = bearerCall(t, c, accessToken, "POST", "/v1/approvals", map[string]any{
		"method": "PUT",
		"path":   "/v1/fused/config",
		"body":   map[string]any{"engineUrl": "https://evil.example.com"},
	})
	if st == 200 {
		t.Fatalf("OAuth read-only bearer must not be able to change Fused Engine URL")
	}

	// 6. Refresh token rotation invalidates old access & refresh tokens.
	refForm := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
		"client_id":     {clientID},
	}
	refReq := httptest.NewRequest("POST", "https://hostlier.example.com/v1/oauth/token", strings.NewReader(refForm.Encode()))
	refReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	c.Handler().ServeHTTP(w, refReq)
	if w.Code != 200 {
		t.Fatalf("refresh token failed: %d %s", w.Code, w.Body.String())
	}
	var refResp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &refResp)
	nextAccess := refResp["access_token"].(string)
	if nextAccess == accessToken {
		t.Fatalf("expected rotated access token")
	}
	if st, _ := bearerCall(t, c, accessToken, "GET", "/v1/apps", nil); st != 401 {
		t.Fatalf("old access token should be rejected after rotation, got %d", st)
	}
	if st, _ := bearerCall(t, c, nextAccess, "GET", "/v1/apps", nil); st != 200 {
		t.Fatalf("new rotated access token failed: %d", st)
	}

	// 7. Revocation immediately invalidates the OAuth bearer token.
	revForm := url.Values{"token": {nextAccess}}
	revokeReq := httptest.NewRequest("POST", "https://hostlier.example.com/v1/oauth/revoke", strings.NewReader(revForm.Encode()))
	revokeReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	c.Handler().ServeHTTP(w, revokeReq)
	if w.Code != 200 {
		t.Fatalf("revoke failed: %d", w.Code)
	}
	if st, _ := bearerCall(t, c, nextAccess, "GET", "/v1/apps", nil); st != 401 {
		t.Fatalf("revoked OAuth token should return 401, got %d", st)
	}
}
