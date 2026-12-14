package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"hostlier/internal/fsguard"
	"hostlier/internal/model"
)

const tokenHelpUsage = "access token presets\naccess token create --name NAME [--type api_key|cli] [--preset PRESET | --actions PERMS] [--app APP[,APP] | --swarm SWARM | --app-prefix PREFIX- --max-apps N [--route-domain DOMAIN] [--keep-apps]] [--secrets NAME[,NAME]] [--create-secrets NAME[,NAME]] [--for 30d | --no-expiry] [--max-uses 100 | --unlimited] [--output PRIVATE_FILE]"

// parseDuration extends Go durations with whole-day suffixes such as 7d, 30d, or 365d.
func parseDuration(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, model.Err("ARGUMENTS", "Duration is required")
	}
	if strings.HasSuffix(raw, "d") {
		days, err := strconv.Atoi(strings.TrimSuffix(raw, "d"))
		if err != nil || days <= 0 {
			return 0, model.Err("ARGUMENTS", "Invalid duration: "+raw)
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, model.Err("ARGUMENTS", "Invalid duration: "+raw)
	}
	return d, nil
}

// accessToken manages one-step scoped API keys and multi-device CLI tokens.
func (s *session) accessToken() error {
	switch s.sub {
	case "presets", "list-presets":
		return s.getPrint("/v1/access/presets")
	case "create":
		return s.createAccessTokenCLI()
	}
	return model.Err("ARGUMENTS", "Usage:\n"+tokenHelpUsage)
}

// createAccessTokenCLI issues a signed device-v1 credential in one owner-approved request.
func (s *session) createAccessTokenCLI() error {
	name := strings.TrimSpace(s.flags["name"])
	if name == "" {
		return model.Err("ARGUMENTS", "Token --name is required\nUsage:\n"+tokenHelpUsage)
	}
	body := map[string]any{"name": name}
	if kind := strings.TrimSpace(s.flags["type"]); kind != "" {
		body["type"] = kind
	}
	restricted, err := s.populateTokenScope(body)
	if err != nil {
		return err
	}
	if restricted {
		if err := s.populateDurationAndUses(body, "30d", 100); err != nil {
			return err
		}
	}
	var result map[string]any
	if err := s.request("POST", "/v1/access/tokens", body, &result); err != nil {
		return err
	}
	if outPath := strings.TrimSpace(s.flags["output"]); outPath != "" {
		return s.writeTokenOutputFile(outPath, result)
	}
	return s.print(result)
}

// populateTokenScope translates CLI permission flags into the controller token request.
func (s *session) populateTokenScope(body map[string]any) (bool, error) {
	preset := strings.TrimSpace(s.flags["preset"])
	if preset != "" {
		body["preset"] = preset
	}
	if s.flags["actions"] != "" {
		body["actions"] = strings.Split(s.flags["actions"], ",")
	}
	if s.flags["app"] != "" {
		body["apps"] = strings.Split(s.flags["app"], ",")
	}
	if s.flags["swarm"] != "" {
		body["swarm"] = s.flags["swarm"]
	}
	if s.flags["app-prefix"] != "" {
		maxApps, err := optionalCount(s.flags["max-apps"], 5, "Invalid maximum app count")
		if err != nil {
			return false, err
		}
		body["appPrefix"] = s.flags["app-prefix"]
		body["maxApps"] = maxApps
		if s.flags["route-domain"] != "" {
			body["routeDomain"] = s.flags["route-domain"]
		}
		if s.flags["keep-apps"] != "" {
			body["keepApps"] = true
		}
	} else if s.flags["max-apps"] != "" || s.flags["route-domain"] != "" || s.flags["keep-apps"] != "" {
		return false, model.Err("ARGUMENTS", "--max-apps, --route-domain and --keep-apps require --app-prefix")
	}
	s.addPairingSecrets(body)
	if (preset == "" || preset == "all") &&
		s.flags["actions"] == "" && s.flags["app"] == "" && s.flags["swarm"] == "" &&
		s.flags["app-prefix"] == "" && s.flags["secrets"] == "" && s.flags["create-secrets"] == "" &&
		s.flags["for"] == "" && s.flags["no-expiry"] == "" && s.flags["max-uses"] == "" && s.flags["unlimited"] == "" {
		return false, nil
	}
	return true, nil
}

// populateDurationAndUses validates mutually exclusive expiry and usage limit flags.
func (s *session) populateDurationAndUses(body map[string]any, defaultFor string, defaultUses int) error {
	if s.flags["no-expiry"] != "" && s.flags["for"] != "" {
		return model.Err("ARGUMENTS", "Use either --for DURATION or --no-expiry, not both")
	}
	if s.flags["no-expiry"] != "" {
		body["noExpiry"] = true
	} else {
		raw := defaultValue(s.flags["for"], defaultFor)
		duration, err := parseDuration(raw)
		if err != nil || duration < time.Minute {
			return model.Err("ARGUMENTS", "Specify --for DURATION (1m to 365d) or --no-expiry")
		}
		body["durationSeconds"] = int64(duration / time.Second)
	}
	if s.flags["unlimited"] != "" && s.flags["max-uses"] != "" {
		return model.Err("ARGUMENTS", "Use either --max-uses N or --unlimited, not both")
	}
	if s.flags["unlimited"] != "" {
		body["unlimitedUses"] = true
	} else {
		uses, err := optionalCount(s.flags["max-uses"], defaultUses, "Invalid maximum use count")
		if err != nil || uses < 1 {
			return model.Err("ARGUMENTS", "Invalid maximum use count")
		}
		body["maxUses"] = uses
	}
	return nil
}

// writeTokenOutputFile writes the standard SDK/CLI JSON credential atomically with 0600 permissions.
func (s *session) writeTokenOutputFile(output string, result map[string]any) error {
	path, err := filepath.Abs(output)
	if err != nil {
		return err
	}
	controllerURL, _ := result["controllerUrl"].(string)
	credential, _ := result["credential"].(string)
	clientID, _ := result["clientId"].(string)
	if controllerURL == "" || credential == "" || clientID == "" {
		return model.Err("ENROLLMENT", "Controller returned incomplete credential metadata")
	}
	data, err := json.MarshalIndent(struct {
		ControllerURL string `json:"controllerUrl"`
		Credential    string `json:"credential"`
		ClientID      string `json:"clientId"`
	}{controllerURL, credential, clientID}, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		return model.Err("SDK_CREDENTIAL_EXISTS", "Credential file already exists; choose a new path")
	}
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	if err = file.Chmod(0600); err == nil {
		_, err = file.Write(append(data, '\n'))
	}
	if err == nil {
		err = file.Sync()
	}
	if err != nil {
		_ = os.Remove(path)
		return err
	}
	if err = file.Close(); err != nil {
		_ = os.Remove(path)
		return err
	}
	if err = fsguard.RestrictToOwner(path, false); err != nil {
		_ = os.Remove(path)
		return err
	}
	summary := map[string]any{}
	for k, v := range result {
		if k != "credential" {
			summary[k] = v
		}
	}
	summary["credentialFile"] = path
	return s.print(summary)
}
