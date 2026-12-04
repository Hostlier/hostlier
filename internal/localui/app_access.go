package localui

import (
	"net/http"
	"net/url"
	"strings"

	"hostlier/internal/emailprotocol"
	"hostlier/internal/model"
)

// appAccessInviteIntent mirrors the operator invite request; link and token permission are optional.
type appAccessInviteIntent struct {
	Email  string `json:"email"`
	Link   bool   `json:"link,omitempty"`
	Tokens bool   `json:"tokens,omitempty"`
}

// appAccessTokenIntent requests an access token; the secret only ever appears in the executed approval result.
type appAccessTokenIntent struct {
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
	TTL   string `json:"ttl,omitempty"`
}

type appAccessPermissionIntent struct {
	Allowed bool `json:"allowed"`
}

// appAccessReadPath maps the invite-only app list, an app's invites and its token metadata.
func appAccessReadPath(parts []string) (string, bool) {
	if len(parts) == 2 && parts[1] == "app-access" {
		return "/v1/app-access", true
	}
	if len(parts) == 4 && parts[1] == "app-access" && validReadIdentity(parts[2]) && (parts[3] == "invites" || parts[3] == "tokens") {
		return "/v1/app-access/" + url.PathEscape(parts[2]) + "/" + parts[3], true
	}
	return "", false
}

// appAccessActionAPI turns dashboard intents into retained approvals; nothing here mutates directly.
func (s *Server) appAccessActionAPI(r *http.Request, parts []string) (any, bool, error) {
	if r.Method != "POST" || len(parts) < 4 || parts[0] != "api" || parts[1] != "app-access" {
		return nil, false, nil
	}
	if !validPathSegment(parts[2]) {
		return nil, true, model.Err("INVALID_REQUEST", "Invalid application name")
	}
	base := "/v1/app-access/" + url.PathEscape(parts[2])
	switch {
	case len(parts) == 4 && parts[3] == "invites":
		var intent appAccessInviteIntent
		if err := decodeStrictJSON(r, &intent, "Expected an email address"); err != nil {
			return nil, true, err
		}
		email, err := emailprotocol.Address(intent.Email)
		if err != nil {
			return nil, true, model.Err("INVALID_EMAIL", "Enter a valid email address")
		}
		result, err := s.submitApproval(r, map[string]any{"method": "POST", "path": base + "/invites", "body": map[string]any{"email": email, "link": intent.Link, "tokens": intent.Tokens}})
		return result, true, err
	case len(parts) == 6 && parts[3] == "invites" && parts[5] == "revoke":
		email, err := emailprotocol.Address(parts[4])
		if err != nil {
			return nil, true, model.Err("INVALID_EMAIL", "Invalid email address")
		}
		result, err := s.submitApproval(r, map[string]any{"method": "DELETE", "path": base + "/invites/" + url.PathEscape(email), "body": map[string]any{}})
		return result, true, err
	case len(parts) == 6 && parts[3] == "invites" && parts[5] == "tokens":
		var intent appAccessPermissionIntent
		if err := decodeStrictJSON(r, &intent, "Expected allowed: true or false"); err != nil {
			return nil, true, err
		}
		email, err := emailprotocol.Address(parts[4])
		if err != nil {
			return nil, true, model.Err("INVALID_EMAIL", "Invalid email address")
		}
		method := "DELETE"
		if intent.Allowed {
			method = "PUT"
		}
		result, err := s.submitApproval(r, map[string]any{"method": method, "path": base + "/invites/" + url.PathEscape(email) + "/tokens", "body": map[string]any{}})
		return result, true, err
	case len(parts) == 4 && parts[3] == "tokens":
		var intent appAccessTokenIntent
		if err := decodeStrictJSON(r, &intent, "Expected an email, optional name and ttl"); err != nil {
			return nil, true, err
		}
		email, err := emailprotocol.Address(intent.Email)
		if err != nil {
			return nil, true, model.Err("INVALID_EMAIL", "Enter a valid email address")
		}
		if len(intent.Name) > 64 || len(intent.TTL) > 16 {
			return nil, true, model.Err("INVALID_REQUEST", "Token name or lifetime is too long")
		}
		result, err := s.submitApproval(r, map[string]any{"method": "POST", "path": base + "/tokens", "body": map[string]any{"email": email, "name": strings.TrimSpace(intent.Name), "ttl": intent.TTL}})
		return result, true, err
	case len(parts) == 6 && parts[3] == "tokens" && parts[5] == "revoke":
		if !validPathSegment(parts[4]) || !strings.HasPrefix(parts[4], "tok_") {
			return nil, true, model.Err("INVALID_REQUEST", "Invalid token id")
		}
		result, err := s.submitApproval(r, map[string]any{"method": "DELETE", "path": base + "/tokens/" + url.PathEscape(parts[4]), "body": map[string]any{}})
		return result, true, err
	}
	return nil, true, model.Err("NOT_FOUND", "Dashboard endpoint not found")
}
