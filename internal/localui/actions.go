package localui

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"hostlier/internal/client"
	"hostlier/internal/config"
	"hostlier/internal/fleet"
	"hostlier/internal/model"
)

// actionIntent limits dashboard controls to explicit reversible application lifecycle requests.
type actionIntent struct {
	Name   string `json:"name"`
	Action string `json:"action"`
}

// domainIntent limits domain proposals to one normalized hostname.
type domainIntent struct {
	Domain string `json:"domain"`
}

// hostEnrollIntent limits server enrollment proposals to one named pinned host.
type hostEnrollIntent struct {
	Name        string `json:"name"`
	URL         string `json:"url"`
	Fingerprint string `json:"fingerprint"`
}

// accessTokenIntent limits API key / scoped CLI token creation proposals to known fields.
type accessTokenIntent struct {
	Name            string   `json:"name"`
	Type            string   `json:"type,omitempty"`
	Preset          string   `json:"preset,omitempty"`
	Swarm           string   `json:"swarm,omitempty"`
	Apps            []string `json:"apps,omitempty"`
	Actions         []string `json:"actions,omitempty"`
	Secrets         []string `json:"secrets,omitempty"`
	CreateSecrets   []string `json:"createSecrets,omitempty"`
	DurationSeconds int64    `json:"durationSeconds,omitempty"`
	NoExpiry        bool     `json:"noExpiry,omitempty"`
	MaxUses         int      `json:"maxUses,omitempty"`
	UnlimitedUses   bool     `json:"unlimitedUses,omitempty"`
	AppPrefix       string   `json:"appPrefix,omitempty"`
	MaxApps         int      `json:"maxApps,omitempty"`
	RouteDomain     string   `json:"routeDomain,omitempty"`
	KeepApps        bool     `json:"keepApps,omitempty"`
}

// fusedConfigIntent updates the controller's admin-only default Fused Engine URL.
type fusedConfigIntent struct {
	EngineURL string `json:"engineUrl"`
}

// fusedConnectIntent initiates a browser OAuth connection to the configured Fused Engine.
type fusedConnectIntent struct {
	Name      string `json:"name,omitempty"`
	EngineURL string `json:"engineUrl,omitempty"`
}

// fusedDisconnectIntent disconnects one named Fused OAuth connection.
type fusedDisconnectIntent struct {
	Name string `json:"name"`
}

// swarmCreateIntent limits swarm creation proposals to one canonical lowercase swarm name.
type swarmCreateIntent struct {
	Name string `json:"name"`
}

// approvalView carries only a review locator and the controller's verified receipt status.
type approvalView struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	Code      string `json:"code"`
	ExpiresAt int64  `json:"expiresAt"`
}

// actionAPI exposes proposal, observation and exact-request execution through independent passkey approval.
func (s *Server) actionAPI(r *http.Request) (any, error) {
	// Dashboard actions always create a retained controller proposal; they never call a mutation directly.
	if r.Method == "POST" && r.URL.Path == "/api/actions" {
		return s.proposeAction(r)
	}
	// Adding or removing a route domain uses the exact same retained approval workflow.
	if r.Method == "POST" && r.URL.Path == "/api/settings/domains" {
		return s.proposeDomain(r)
	}
	if r.Method == "POST" && r.URL.Path == "/api/settings/domains/remove" {
		return s.proposeDomainRemove(r)
	}
	// Enrolling a fleet server requires an explicit pinned fingerprint and controller approval.
	if r.Method == "POST" && r.URL.Path == "/api/hosts/enroll" {
		return s.proposeHostEnroll(r)
	}
	// Creating a scoped API key or CLI token always goes through controller approval.
	if r.Method == "POST" && r.URL.Path == "/api/access/tokens" {
		return s.proposeAccessToken(r)
	}
	// Setting the controller's Fused Engine URL is an admin-only approval-gated mutation.
	if r.Method == "POST" && r.URL.Path == "/api/fused/config" {
		return s.proposeFusedConfig(r)
	}
	// Connecting or disconnecting a Fused account goes through controller approval.
	if r.Method == "POST" && r.URL.Path == "/api/fused/connect" {
		return s.proposeFusedConnect(r)
	}
	if r.Method == "POST" && r.URL.Path == "/api/fused/disconnect" {
		return s.proposeFusedDisconnect(r)
	}
	// Creating a swarm goes through the exact-request approval workflow.
	if r.Method == "POST" && r.URL.Path == "/api/swarms" {
		return s.proposeSwarmCreate(r)
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	// Delegate workflow, function, and deployment resource mutations to the dedicated workload handler.
	if result, handled, err := s.workloadActionAPI(r, parts); handled {
		return result, err
	}
	if r.Method == "POST" && len(parts) == 4 && parts[0] == "api" && parts[1] == "swarms" && parts[3] == "delete" && validPathSegment(parts[2]) {
		return s.submitApproval(r, map[string]any{"method": "DELETE", "path": "/v1/swarms/" + url.PathEscape(parts[2]), "body": map[string]any{}})
	}
	if r.Method == "POST" && len(parts) == 5 && parts[0] == "api" && parts[1] == "swarms" && parts[3] == "members" && validPathSegment(parts[2]) && validPathSegment(parts[4]) {
		return s.submitApproval(r, map[string]any{"method": "POST", "path": "/v1/swarms/" + url.PathEscape(parts[2]) + "/members/" + url.PathEscape(parts[4]), "body": map[string]any{}})
	}
	if result, handled, err := s.appAccessActionAPI(r, parts); handled {
		return result, err
	}
	if r.Method == "POST" && len(parts) == 5 && parts[0] == "api" && parts[1] == "access" && parts[4] == "revoke" {
		if parts[2] == "clients" && validPathSegment(parts[3]) {
			return s.submitApproval(r, map[string]any{"method": "POST", "path": "/v1/clients/" + url.PathEscape(parts[3]) + "/revoke", "body": map[string]any{}})
		}
		if parts[2] == "authorizations" && validPathSegment(parts[3]) {
			return s.submitApproval(r, map[string]any{"method": "POST", "path": "/v1/authorizations/" + url.PathEscape(parts[3]) + "/revoke", "body": map[string]any{}})
		}
	}
	// Do not expose a generic proxy or allow arbitrary controller path construction.
	if len(parts) < 3 || len(parts) > 4 || parts[0] != "api" || parts[1] != "approvals" {
		return nil, model.Err("NOT_FOUND", "Dashboard endpoint not found")
	}
	s.mu.Lock()
	known := s.approvals[parts[2]]
	s.mu.Unlock()
	// Only proposals created through this local session can be inspected or executed here.
	if !known {
		return nil, model.Err("NOT_FOUND", "Approval not found in this dashboard session")
	}
	path := "/v1/approvals/" + url.PathEscape(parts[2])
	return s.approvalAPI(r, path, parts)
}

// approvalAPI preserves the controller's distinction between observing and executing an approval.
func (s *Server) approvalAPI(r *http.Request, path string, parts []string) (any, error) {
	// Observation cannot consume or execute an approved request.
	if r.Method == "GET" && len(parts) == 3 {
		var view approvalView
		err := s.remote.Request(r.Context(), "GET", path, nil, &view)
		return view, err
	}
	// The controller independently verifies passkey authority, generation and exact retained intent.
	if r.Method == "POST" && len(parts) == 4 && parts[3] == "execute" {
		var result any
		err := s.remote.Request(r.Context(), "POST", path+"/execute", map[string]any{}, &result)
		// A successful receipt releases controller-switch protection and refreshes cached reads.
		if err == nil {
			s.recordFusedExecution(parts[2], result)
			s.mu.Lock()
			delete(s.approvals, parts[2])
			s.mu.Unlock()
			s.readMu.Lock()
			s.pageReads = make(map[string]*readEntry)
			s.readMu.Unlock()
		}
		return result, err
	}
	return nil, model.Err("NOT_FOUND", "Dashboard endpoint not found")
}

// proposeAction validates bounded intent and reserves capacity before contacting the controller.
func (s *Server) proposeAction(r *http.Request) (any, error) {
	intent, err := decodeActionIntent(r)
	// Invalid or oversized input cannot acquire a retained approval proposal.
	if err != nil {
		return nil, err
	}
	return s.submitApproval(r, map[string]any{"method": "POST", "path": "/v1/apps/" + url.PathEscape(intent.Name) + "/action", "body": map[string]any{"action": intent.Action, "purge": false}})
}

// proposeDomain validates a normalized hostname before submitting a retained domain proposal.
func (s *Server) proposeDomain(r *http.Request) (any, error) {
	var intent domainIntent
	// Reject oversized or unexpected fields before domain validation.
	if err := decodeStrictJSON(r, &intent, "Expected one domain name"); err != nil {
		return nil, err
	}
	domain, err := config.NormalizeDomain(intent.Domain)
	// Reject malformed hostnames before contacting the controller.
	if err != nil {
		return nil, err
	}
	return s.submitApproval(r, map[string]any{"method": "POST", "path": "/v1/domains", "body": map[string]any{"domain": domain}})
}

// proposeDomainRemove validates a normalized hostname before submitting a retained domain deletion proposal.
func (s *Server) proposeDomainRemove(r *http.Request) (any, error) {
	var intent domainIntent
	if err := decodeStrictJSON(r, &intent, "Expected one domain name"); err != nil {
		return nil, err
	}
	domain, err := config.NormalizeDomain(intent.Domain)
	if err != nil {
		return nil, err
	}
	return s.submitApproval(r, map[string]any{"method": "DELETE", "path": "/v1/domains/" + url.PathEscape(domain), "body": map[string]any{}})
}

// proposeHostEnroll validates host name, optional HTTPS origin and pinned SHA-256 fingerprint.
func (s *Server) proposeHostEnroll(r *http.Request) (any, error) {
	var intent hostEnrollIntent
	// Reject oversized or unexpected fields before enrollment validation.
	if err := decodeStrictJSON(r, &intent, "Expected a host name and SHA-256 fingerprint"); err != nil {
		return nil, err
	}
	intent.Name = strings.TrimSpace(intent.Name)
	intent.URL = strings.TrimRight(strings.TrimSpace(intent.URL), "/")
	intent.Fingerprint = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(intent.Fingerprint), "sha256:"))
	// Enforce canonical host identity and certificate pin before proposing enrollment.
	if !fleet.ValidHostName(intent.Name) || !fleet.ValidPin(intent.Fingerprint) {
		return nil, model.Err("INVALID_HOST", "Enter a valid host name (letters, digits, hyphens) and SHA-256 fingerprint")
	}
	// When supplied, a peer address must be a plain HTTPS origin without credentials or query strings.
	if intent.URL != "" && !validPeerOrigin(intent.URL) {
		return nil, model.Err("INVALID_HOST", "Server URL must be an HTTPS origin such as https://host.example.com:8443")
	}
	body := map[string]any{"name": intent.Name, "fingerprint": intent.Fingerprint}
	if intent.URL != "" {
		body["url"] = intent.URL
	}
	return s.submitApproval(r, map[string]any{"method": "POST", "path": "/v1/hosts", "body": body})
}

// proposeAccessToken validates a scoped API key or CLI token request before proposing it.
func (s *Server) proposeAccessToken(r *http.Request) (any, error) {
	var intent accessTokenIntent
	if err := decodeStrictJSON(r, &intent, "Expected a valid access token request"); err != nil {
		return nil, err
	}
	intent.Name = strings.TrimSpace(intent.Name)
	if intent.Name == "" || len(intent.Name) > 100 {
		return nil, model.Err("INVALID_REQUEST", "Enter a token name (1–100 characters)")
	}
	return s.submitApproval(r, map[string]any{"method": "POST", "path": "/v1/access/tokens", "body": intent})
}

// proposeFusedConfig proposes updating the controller's default Fused Engine URL (admin-only on controller).
func (s *Server) proposeFusedConfig(r *http.Request) (any, error) {
	var intent fusedConfigIntent
	if err := decodeStrictJSON(r, &intent, "Expected a Fused Engine URL"); err != nil {
		return nil, err
	}
	raw := strings.TrimRight(strings.TrimSpace(intent.EngineURL), "/")
	if raw != "" && !validPeerOrigin(raw) {
		return nil, model.Err("INVALID_REQUEST", "Fused Engine URL must be an HTTPS origin such as https://eng.usefused.com")
	}
	return s.submitApproval(r, map[string]any{"method": "PUT", "path": "/v1/fused/config", "body": map[string]any{"engineUrl": raw}})
}

// proposeFusedConnect proposes initiating a Fused OAuth connection via the controller's callback.
func (s *Server) proposeFusedConnect(r *http.Request) (any, error) {
	var intent fusedConnectIntent
	if err := decodeStrictJSON(r, &intent, "Expected a Fused connection name"); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(intent.Name)
	if name == "" {
		name = "default"
	}
	if !validPathSegment(name) {
		return nil, model.Err("INVALID_REQUEST", "Enter a valid connection name")
	}
	body := map[string]any{
		"redirectUri": s.origin + "/fused/callback",
	}
	if engineURL := strings.TrimRight(strings.TrimSpace(intent.EngineURL), "/"); engineURL != "" {
		if !validPeerOrigin(engineURL) {
			return nil, model.Err("INVALID_REQUEST", "Fused Engine URL must be an HTTPS origin")
		}
		body["engineUrl"] = engineURL
	}
	view, err := s.submitApproval(r, map[string]any{"method": "POST", "path": "/v1/fused/" + url.PathEscape(name) + "/connect", "body": body})
	if err != nil {
		return nil, err
	}
	if approval, ok := view.(approvalView); ok {
		s.recordFusedApproval(approval.ID, name)
	}
	return view, nil
}

// proposeFusedDisconnect proposes revoking and removing one Fused connection.
func (s *Server) proposeFusedDisconnect(r *http.Request) (any, error) {
	var intent fusedDisconnectIntent
	if err := decodeStrictJSON(r, &intent, "Expected a Fused connection name"); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(intent.Name)
	if !validPathSegment(name) {
		return nil, model.Err("INVALID_REQUEST", "Enter a valid connection name")
	}
	return s.submitApproval(r, map[string]any{"method": "DELETE", "path": "/v1/fused/" + url.PathEscape(name), "body": map[string]any{}})
}

// proposeSwarmCreate validates a canonical swarm name before submitting a retained approval proposal.
func (s *Server) proposeSwarmCreate(r *http.Request) (any, error) {
	var intent swarmCreateIntent
	if err := decodeStrictJSON(r, &intent, "Expected one swarm name"); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(intent.Name)
	if !model.ValidSwarmName(name) {
		return nil, model.Err("INVALID_SWARM", "Choose a lowercase swarm name with letters, digits and hyphens")
	}
	return s.submitApproval(r, map[string]any{"method": "POST", "path": "/v1/swarms", "body": map[string]any{"name": name}})
}

// validPathSegment ensures an identifier is a single safe URL path segment.
func validPathSegment(value string) bool {
	return value != "" && len(value) <= 128 && !strings.ContainsAny(value, "/%?#\\\x00\r\n") && value != "." && value != ".."
}

// validPeerOrigin checks that an optional enrolled host URL is an HTTPS origin with no path or userinfo.
func validPeerOrigin(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.Path == "" && u.RawQuery == "" && u.Fragment == ""
}

// submitApproval reserves session capacity and stores only verified approval IDs returned by the controller.
func (s *Server) submitApproval(r *http.Request, request map[string]any) (any, error) {
	reservation := client.RequestID()
	// Reserve before network work so concurrent browser requests cannot exceed the session bound.
	if !s.reserveApproval(reservation) {
		return nil, model.Err("APPROVAL_LIMIT", "Restart the dashboard after inspecting its retained approvals")
	}
	var view approvalView
	err := s.remote.Request(r.Context(), "POST", "/v1/approvals", request, &view)
	s.mu.Lock()
	delete(s.approvals, reservation)
	// Store only canonical response identifiers safe for the narrow follow-up routes.
	if err == nil && validApprovalView(view) {
		s.approvals[view.ID] = true
	} else if err == nil { // A malformed successful receipt cannot become local execution authority.
		err = model.Err("EVENT_PROTOCOL", "Invalid approval receipt")
	}
	s.mu.Unlock()
	return view, err
}

// decodeStrictJSON bounds size and rejects trailing tokens or unrecognized fields.
func decodeStrictJSON(r *http.Request, target any, message string) error {
	return decodeBoundedJSON(r, 4096, target, message)
}

// decodeBoundedJSON reads at most maxBytes and decodes exactly one strict JSON object.
func decodeBoundedJSON(r *http.Request, maxBytes int64, target any, message string) error {
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	// Reject oversized payloads before JSON parsing.
	if err != nil || int64(len(data)) > maxBytes {
		return model.Err("INVALID_REQUEST", "Request exceeds size limit")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	// Reject unknown fields and trailing data.
	if decoder.Decode(target) != nil || decoder.Decode(new(any)) != io.EOF {
		return model.Err("INVALID_REQUEST", message)
	}
	return nil
}

// decodeActionIntent verifies the entire bounded body before recording visible browser intent.
func decodeActionIntent(r *http.Request) (actionIntent, error) {
	var intent actionIntent
	data, err := io.ReadAll(io.LimitReader(r.Body, 4097))
	// Whitespace cannot hide a second payload beyond the decoding limit.
	if err != nil || len(data) > 4096 {
		return intent, model.Err("INVALID_REQUEST", "Application action exceeds request limit")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	// Trailing content and unknown fields cannot silently change the visible action.
	if decoder.Decode(&intent) != nil || decoder.Decode(new(any)) != io.EOF {
		return intent, model.Err("INVALID_REQUEST", "Expected one application action")
	}
	// Limit controls to start, stop and restart under the existing controller approval workflow.
	if !validActionIntent(intent) {
		return intent, model.Err("INVALID_ACTION", "Choose an application and start, stop or restart")
	}
	return intent, nil
}

// reserveApproval prevents unbounded proposal tracking without holding a lock across network work.
func (s *Server) reserveApproval(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Retained session proposals are bounded even with concurrent action requests.
	if len(s.approvals) >= 64 {
		return false
	}
	s.approvals[id] = true
	return true
}

// validActionIntent keeps names canonical before constructing a controller path.
func validActionIntent(intent actionIntent) bool {
	// Actions have no arbitrary command, purge flag or provider payload.
	if intent.Action != "start" && intent.Action != "stop" && intent.Action != "restart" {
		return false
	}
	// Names are a single bounded path segment, never a URL or encoded route.
	if intent.Name == "" || len(intent.Name) > 200 || strings.ContainsAny(intent.Name, "/%?#\\\x00\r\n") || intent.Name == "." || intent.Name == ".." {
		return false
	}
	return true
}

// validApprovalView accepts a bounded terminal locator without accepting controller-supplied commands or links.
func validApprovalView(view approvalView) bool {
	if len(view.Code) != 16 {
		return false
	}
	for _, char := range view.Code {
		if !(char >= '0' && char <= '9') && !(char >= 'A' && char <= 'F') {
			return false
		}
	}
	return view.ID != "" && len(view.ID) <= 128 && !strings.ContainsAny(view.ID, "/%?#\\\x00\r\n")
}
