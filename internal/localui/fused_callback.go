package localui

import (
	"net/http"
	"net/url"
	"time"
)

// fusedRelayState tracks one in-flight browser OAuth attempt bound to its controller generation.
type fusedRelayState struct {
	name       string
	generation uint64
	expiresAt  time.Time
}

// recordFusedApproval remembers which Fused connection name an approval ID will initiate.
func (s *Server) recordFusedApproval(approvalID, name string) {
	if approvalID == "" || name == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fusedApprovals == nil {
		s.fusedApprovals = map[string]string{}
	}
	s.fusedApprovals[approvalID] = name
}

// recordFusedExecution captures the controller-issued OAuth state so GET /fused/callback can relay the code.
func (s *Server) recordFusedExecution(approvalID string, result any) {
	s.mu.Lock()
	name, ok := s.fusedApprovals[approvalID]
	delete(s.fusedApprovals, approvalID)
	s.mu.Unlock()
	if !ok {
		return
	}
	payload, ok := result.(map[string]any)
	if !ok {
		return
	}
	rawURL, _ := payload["authorizationUrl"].(string)
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return
	}
	state := parsed.Query().Get("state")
	if state == "" {
		return
	}
	expiresAt := time.Now().Add(10 * time.Minute)
	if rawExp, ok := payload["expiresAt"].(string); ok {
		if t, err := time.Parse(time.RFC3339Nano, rawExp); err == nil && t.After(time.Now()) {
			expiresAt = t
		}
	}
	_, generation := s.readAuthority()
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fusedStates == nil {
		s.fusedStates = map[string]fusedRelayState{}
	}
	// Prune expired attempts and bound pending callback state capacity.
	for k, v := range s.fusedStates {
		if now.After(v.expiresAt) {
			delete(s.fusedStates, k)
		}
	}
	if len(s.fusedStates) >= 32 {
		return
	}
	s.fusedStates[state] = fusedRelayState{name: name, generation: generation, expiresAt: expiresAt}
}

// serveFusedCallback accepts the browser redirect from Fused Engine and relays the code to the controller.
func (s *Server) serveFusedCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	if len(r.URL.RawQuery) >= 8192 {
		http.Error(w, "Invalid OAuth callback", http.StatusBadRequest)
		return
	}
	state := r.URL.Query().Get("state")
	if state == "" {
		http.Error(w, "Invalid OAuth callback", http.StatusBadRequest)
		return
	}
	// Consume the state atomically so replayed callbacks can never trigger a second exchange.
	s.mu.Lock()
	pending, ok := s.fusedStates[state]
	delete(s.fusedStates, state)
	s.mu.Unlock()
	if !ok || time.Now().After(pending.expiresAt) {
		http.Error(w, "OAuth authorization expired or already used. Start again from Hostlier.", http.StatusBadRequest)
		return
	}
	remote, generation := s.readAuthority()
	if remote == nil || generation != pending.generation {
		http.Error(w, "Controller selection changed during OAuth. Start again from Hostlier.", http.StatusConflict)
		return
	}
	body := map[string]string{
		"state": state,
		"code":  r.URL.Query().Get("code"),
		"error": r.URL.Query().Get("error"),
	}
	var connected any
	if err := remote.Request(r.Context(), "POST", "/v1/fused/"+url.PathEscape(pending.name)+"/complete", body, &connected); err != nil {
		http.Error(w, "Authorization failed. Return to Hostlier and try again.", http.StatusBadRequest)
		return
	}
	// Clear cached settings reads so the dashboard immediately reflects the connected account.
	s.readMu.Lock()
	s.pageReads = make(map[string]*readEntry)
	s.readMu.Unlock()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("Connected to Fused. You can close this tab and return to Hostlier.\n"))
}
