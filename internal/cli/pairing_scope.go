package cli

import (
	"hostlier/internal/model"
	"strconv"
	"strings"
	"time"
)

// pairingScope sends no restrictions only when every permission flag was omitted.
func (s *session) pairingScope() (map[string]any, error) {
	scope := map[string]any{}
	// An explicit flag, including a zero or empty value, selects bounded validation.
	if !s.hasPairingRestrictions() {
		return scope, nil
	}
	// A supplied scope must not be ignored when deciding whether authority is unrestricted.
	if mode, present := s.flags["scope"]; present && mode != "deploy" && mode != "actions" {
		return nil, model.Err("ARGUMENTS", "Restricted pairing supports --scope deploy or actions; omit all permission flags for all access")
	}
	preset := strings.TrimSpace(s.flags["preset"])
	if preset != "" {
		scope["preset"] = preset
	}
	if s.flags["no-expiry"] != "" && s.flags["for"] != "" {
		return nil, model.Err("ARGUMENTS", "Use either --for DURATION or --no-expiry, not both")
	}
	if s.flags["no-expiry"] != "" {
		scope["noExpiry"] = true
	} else {
		duration, err := parseDuration(s.flags["for"])
		// Partial restrictions cannot silently escalate to full administrative authority.
		if err != nil || duration < time.Minute {
			return nil, model.Err("ARGUMENTS", "Restricted access requires --for DURATION (1m–365d) or --no-expiry; omit all permission flags for all access")
		}
		scope["durationSeconds"] = int64(duration / time.Second)
	}
	if s.flags["app"] == "" && s.flags["actions"] == "" && preset == "" && s.flags["app-prefix"] == "" {
		return nil, model.Err("ARGUMENTS", "Restricted access requires --preset PRESET, --actions PERMISSIONS, --app APP, or --app-prefix PREFIX-")
	}
	if s.flags["unlimited"] != "" && s.flags["max-uses"] != "" {
		return nil, model.Err("ARGUMENTS", "Use either --max-uses N or --unlimited, not both")
	}
	if s.flags["unlimited"] != "" {
		scope["unlimitedUses"] = true
	} else {
		uses, err := strconv.Atoi(defaultValue(s.flags["max-uses"], "20"))
		// Numeric errors and explicit zero values must remain errors.
		if err != nil || uses < 1 {
			return nil, model.Err("ARGUMENTS", "Invalid maximum use count")
		}
		scope["maxUses"] = uses
	}
	if s.flags["scope"] == "actions" && s.flags["actions"] == "" && preset == "" || s.flags["scope"] == "deploy" && (s.flags["actions"] != "" || preset != "") {
		return nil, model.Err("ARGUMENTS", "Action permissions require --actions or --preset with --scope actions (or omit --scope)")
	}
	if s.flags["app"] != "" {
		scope["apps"] = strings.Split(s.flags["app"], ",")
	}
	if s.flags["actions"] != "" {
		scope["actions"] = strings.Split(s.flags["actions"], ",")
	}
	if s.flags["swarm"] != "" {
		if s.flags["actions"] == "" && preset == "" {
			return nil, model.Err("ARGUMENTS", "--swarm requires --actions or --preset")
		}
		scope["swarm"] = s.flags["swarm"]
	}
	if s.flags["app-prefix"] != "" {
		maxApps, err := optionalCount(s.flags["max-apps"], 5, "Invalid maximum app count")
		if err != nil {
			return nil, err
		}
		scope["appPrefix"] = s.flags["app-prefix"]
		scope["maxApps"] = maxApps
		if s.flags["route-domain"] != "" {
			scope["routeDomain"] = s.flags["route-domain"]
		}
		if s.flags["keep-apps"] != "" {
			scope["keepApps"] = true
		}
	}
	s.addPairingSecrets(scope)
	return scope, nil
}

// addPairingSecrets includes only explicitly named secret permissions.
func (s *session) addPairingSecrets(scope map[string]any) {
	// Copy the two distinct secret capabilities without adding defaults.
	for flag, field := range map[string]string{"secrets": "secrets", "create-secrets": "createSecrets"} {
		// Missing names confer no secret authority on a restricted grant.
		if s.flags[flag] != "" {
			scope[field] = strings.Split(s.flags[flag], ",")
		}
	}
}

// hasPairingRestrictions distinguishes omitted permission flags from explicit empty values.
func (s *session) hasPairingRestrictions() bool {
	// Each supported permission flag narrows the requested connection.
	for _, name := range []string{"preset", "swarm", "actions", "scope", "app", "app-prefix", "max-apps", "route-domain", "keep-apps", "secrets", "create-secrets", "for", "no-expiry", "max-uses", "unlimited"} {
		// Flag presence is intentional even when its value is invalid.
		if _, present := s.flags[name]; present {
			return true
		}
	}
	return false
}
