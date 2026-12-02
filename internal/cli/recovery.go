package cli

import (
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"time"

	"hostlier/internal/model"
)

// backup exposes recurring policy, service-isolated backup, portable import and durable recovery-job observation.
func (s *session) backup() error {
	// Select the explicit recovery operation or native engine behavior.
	switch s.sub {
	// Handle only this supported recovery operation or retained state.
	case "destinations":
		return s.getPrint("/v1/backup-destinations")
	// Handle only this supported recovery operation or retained state.
	case "list", "":
		if app := s.flags["app"]; app != "" {
			return s.getPrint("/v1/apps/" + url.PathEscape(app) + "/backups")
		}
		return s.getPrint("/v1/backup-policies")
	case "app":
		if s.target == "" {
			return model.Err("ARGUMENTS", "Use backup app APP [--dependency DEP]")
		}
		body := map[string]any{}
		if dep := s.flags["dependency"]; dep != "" {
			body["dependency"] = dep
		}
		return s.recoveryMutation("/v1/apps/"+url.PathEscape(s.target)+"/backups", body)
	case "export":
		return s.backupAppExport()
	case "restore":
		return s.backupAppRestore()
	case "volume":
		return s.backupVolumeCreate()
	case "volumes", "volume-list":
		if app := s.flags["app"]; app != "" {
			return s.getPrint("/v1/apps/" + url.PathEscape(app) + "/volumes/backups")
		}
		return model.Err("ARGUMENTS", "Use backup volumes --app APP")
	case "volume-export":
		return s.backupVolumeExport()
	case "volume-restore":
		return s.backupVolumeRestore()
	// Handle only this supported recovery operation or retained state.
	case "objects":
		return s.getPrint("/v1/backup-destinations/" + url.PathEscape(s.target) + "/objects")
	case "controller-objects":
		return s.getPrint("/v1/backup-destinations/" + url.PathEscape(s.target) + "/controller-objects")
	case "volume-objects":
		return s.getPrint("/v1/backup-destinations/" + url.PathEscape(s.target) + "/volume-objects")
	// Handle only this supported recovery operation or retained state.
	case "job":
		return s.recoveryJob(s.target)
	// Handle only this supported recovery operation or retained state.
	case "run", "disable":
		return s.recoveryMutation("/v1/backup-policies/"+url.PathEscape(s.target)+"/"+s.sub, map[string]any{})
	// Handle only this supported recovery operation or retained state.
	case "import":
		body, err := s.destinationIntent()
		// Return command or controller errors before presenting recovery as successful.
		if err != nil {
			return err
		}
		body["objectKey"] = s.target
		return s.recoveryMutation("/v1/backup-imports", body)
	// Handle only this supported recovery operation or retained state.
	case "policy":
		return s.backupPolicy()
	}
	return model.Err("ARGUMENTS", "Use backup destinations|objects|controller-objects|volume-objects|list|app|export|restore|volumes|volume|volume-export|volume-restore|policy|run|disable|import|job")
}

func (s *session) backupAppExport() error {
	app := s.flags["app"]
	output := s.flags["output"]
	if s.target == "" || app == "" || output == "" {
		return model.Err("ARGUMENTS", "Use backup export BACKUP_ID --app APP --output FILE")
	}
	if !filepath.IsAbs(output) {
		output = filepath.Join(s.cwd, output)
	}
	base := "/v1/apps/" + url.PathEscape(app) + "/backups/" + url.PathEscape(s.target)
	res, err := s.exportViaSession(base, output)
	if err != nil {
		return err
	}
	return s.print(map[string]any{"backupId": res.BackupID, "name": res.Name, "type": res.Type, "ownerApplication": res.OwnerApplication, "output": output, "bytes": res.Bytes})
}

func (s *session) backupAppRestore() error {
	app := s.flags["app"]
	target := s.flags["target"]
	if s.target == "" || app == "" || target == "" {
		return model.Err("ARGUMENTS", "Use backup restore BACKUP_ID --app APP --target NEW_DB [--storage SIZE]")
	}
	body := map[string]any{"target": target}
	if storage := s.flags["storage"]; storage != "" {
		body["storage"] = storage
	}
	path := "/v1/apps/" + url.PathEscape(app) + "/backups/" + url.PathEscape(s.target) + "/restore"
	return s.recoveryMutation(path, body)
}

func (s *session) backupVolumeCreate() error {
	app := s.target
	vol := s.flags["volume"]
	if vol == "" {
		vol = s.position(3)
	}
	if app == "" || vol == "" {
		return model.Err("ARGUMENTS", "Use backup volume APP VOLUME [--destination ID] [--stop] [--output FILE]")
	}
	body := map[string]any{}
	if dest := s.flags["destination"]; dest != "" {
		body["destination"] = dest
	}
	if s.flags["stop"] == "true" {
		body["stop"] = true
	}
	var created map[string]any
	path := "/v1/apps/" + url.PathEscape(app) + "/volumes/" + url.PathEscape(vol) + "/backup"
	if err := s.request("POST", path, body, &created); err != nil {
		return err
	}
	if output := s.flags["output"]; output != "" {
		id, _ := created["id"].(string)
		if id == "" {
			return model.Err("BACKUP_RESPONSE", "Controller returned no volume backup ID")
		}
		if !filepath.IsAbs(output) {
			output = filepath.Join(s.cwd, output)
		}
		base := "/v1/apps/" + url.PathEscape(app) + "/volumes/backups/" + url.PathEscape(id)
		res, err := s.exportViaSession(base, output)
		if err != nil {
			return err
		}
		return s.print(map[string]any{"backupId": id, "application": app, "volume": vol, "output": output, "bytes": res.Bytes})
	}
	return s.print(created)
}

func (s *session) backupVolumeExport() error {
	app := s.flags["app"]
	output := s.flags["output"]
	if s.target == "" || app == "" || output == "" {
		return model.Err("ARGUMENTS", "Use backup volume-export BACKUP_ID --app APP --output FILE")
	}
	if !filepath.IsAbs(output) {
		output = filepath.Join(s.cwd, output)
	}
	base := "/v1/apps/" + url.PathEscape(app) + "/volumes/backups/" + url.PathEscape(s.target)
	res, err := s.exportViaSession(base, output)
	if err != nil {
		return err
	}
	return s.print(map[string]any{"backupId": res.BackupID, "name": res.Name, "type": "volume", "ownerApplication": res.OwnerApplication, "output": output, "bytes": res.Bytes})
}

func (s *session) backupVolumeRestore() error {
	app := s.flags["app"]
	vol := s.flags["volume"]
	if s.target == "" || app == "" || vol == "" {
		return model.Err("ARGUMENTS", "Use backup volume-restore BACKUP_ID --app APP --volume VOLUME")
	}
	path := "/v1/apps/" + url.PathEscape(app) + "/volumes/" + url.PathEscape(vol) + "/restore"
	return s.recoveryMutation(path, map[string]any{"backupId": s.target})
}

// destinationIntent retrieves the nonsecret storage fingerprint before proposing exact human approval.
func (s *session) destinationIntent() (map[string]any, error) {
	var result struct {
		Destinations []struct{ ID, Fingerprint string }
	}
	// Return command or controller errors before presenting recovery as successful.
	if err := s.request("GET", "/v1/backup-destinations", nil, &result); err != nil {
		return nil, err
	}
	// Inspect each retained item before advancing recovery state.
	for _, destination := range result.Destinations {
		// Advance only after the required recovery invariant holds.
		if destination.ID == s.flags["destination"] {
			return map[string]any{"destination": destination.ID, "destinationFingerprint": destination.Fingerprint}, nil
		}
	}
	return nil, model.Err("ARGUMENTS", "Choose an operator-configured --destination; inspect backup destinations")
}

// backupPolicy prepares recurring snapshot and restore-test authority with explicit retention.
func (s *session) backupPolicy() error {
	every, err := time.ParseDuration(s.flags["every"])
	// Return command or controller errors before presenting recovery as successful.
	if err != nil {
		return model.Err("ARGUMENTS", "Use --every 24h with an interval of at least one hour")
	}
	retain, err := strconv.Atoi(s.flags["retain"])
	// Return command or controller errors before presenting recovery as successful.
	if err != nil {
		return model.Err("ARGUMENTS", "Use --retain COUNT")
	}
	body, err := s.destinationIntent()
	// Return command or controller errors before presenting recovery as successful.
	if err != nil {
		return err
	}
	body["name"] = s.target
	if s.flags["controller"] == "true" {
		body["targetKind"] = "controller"
		body["resource"] = "@controller"
	} else {
		body["resource"] = s.flags["resource"]
	}
	body["everySeconds"] = int64(every / time.Second)
	body["retain"] = retain
	return s.recoveryMutation("/v1/backup-policies", body)
}

// resourceUpgrade creates a new named database and never performs an implicit image replacement.
func (s *session) resourceUpgrade() error {
	// Advance only after the required recovery invariant holds.
	if s.sub == "upgrade-status" {
		return s.recoveryJob(s.target)
	}
	// Advance only after the required recovery invariant holds.
	if s.sub == "cutover" || s.sub == "abort-upgrade" {
		action := "cutover"
		// Advance only after the required recovery invariant holds.
		if s.sub == "abort-upgrade" {
			action = "abort"
		}
		return s.recoveryMutation("/v1/recovery-jobs/"+url.PathEscape(s.target)+"/"+action, map[string]any{})
	}
	body, err := s.destinationIntent()
	// Return command or controller errors before presenting recovery as successful.
	if err != nil {
		return err
	}
	body["resource"] = s.target
	body["target"] = s.flags["target"]
	body["to"] = s.flags["to"]
	return s.recoveryMutation("/v1/upgrades", body)
}

// recoveryMutation uses the existing hardware-approval protocol and prints durable job identity immediately.
func (s *session) recoveryMutation(path string, body any) error {
	var result map[string]any
	// Return command or controller errors before presenting recovery as successful.
	if err := s.request("POST", path, body, &result); err != nil {
		return err
	}
	// Advance only after the required recovery invariant holds.
	if id, ok := result["id"].(string); ok && result["kind"] != nil && s.flags["watch"] != "" {
		return s.recoveryJob(id)
	}
	return s.print(result)
}

// recoveryJob watches retained state without treating Ctrl-C as cancellation of database work.
func (s *session) recoveryJob(id string) error {
	// Reject this request: Recovery job ID required.
	if id == "" {
		return model.Err("ARGUMENTS", "Recovery job ID required")
	}
	path := "/v1/recovery-jobs/" + url.PathEscape(id)
	if s.flags["watch"] == "" {
		return s.getPrint(path)
	}
	return s.watchReceipt(s.flags["on"], path, func(data json.RawMessage) error {
		var result map[string]any
		if err := json.Unmarshal(data, &result); err != nil {
			return err
		}
		if result["status"] == "running" || result["status"] == "queued" {
			fmt.Fprintln(s.errOut, "Recovery phase:", result["phase"])
			return nil
		}
		return s.print(result)
	})
}
