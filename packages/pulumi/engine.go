// Package pulumi implements optional constrained update plans through the Go Automation API.
package pulumi

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hostlier/packages/iac"
	"hostlier/pkg/packagekit"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/pulumi/pulumi/sdk/v3/go/auto"
	"github.com/pulumi/pulumi/sdk/v3/go/auto/optpreview"
	"github.com/pulumi/pulumi/sdk/v3/go/auto/optup"
)

// Engine supports pinned prebuilt Go programs and a local file backend.
type Engine struct{}

// New keeps the optional Automation API dependency outside the controller module.
func New(catalog map[string]iac.Installed) (packagekit.Handler, error) {
	return iac.New(Engine{}, catalog)
}

// Name identifies the package contract.
func (Engine) Name() string { return "pulumi" }

// Guarantee accurately labels incremental enforcement and experimental plan format.
func (Engine) Guarantee() string {
	return "Pulumi: experimental saved constrained update plan; a later mismatch can follow earlier completed mutations."
}

// stackName gives one stable native ownership key across approved updates.
func stackName(e iac.Execution) string {
	sum := sha256.Sum256([]byte(e.Owner))
	return "owner-" + hex.EncodeToString(sum[:12])
}

// workspace uses an explicitly supplied command and never inherits controller credentials.
func workspace(ctx context.Context, e iac.Execution) (auto.Workspace, error) {
	if err := version(ctx, e); err != nil {
		return nil, err
	}
	env := map[string]string{"PULUMI_BACKEND_URL": "file://" + e.Backend, "PULUMI_HOME": filepath.Join(e.Workspace, "home"), "PULUMI_SKIP_UPDATE_CHECK": "true", "PULUMI_DISABLE_AUTOMATIC_PLUGIN_ACQUISITION": "true", "GOROOT": filepath.Join(e.Installed.Bundle.Root, "goroot"), "GOTOOLCHAIN": "local", "GOPROXY": "off", "GOSUMDB": "off", "GOENV": "off"}
	for k, v := range e.Environment {
		env[k] = v
	}
	if _, ok := env["PULUMI_CONFIG_PASSPHRASE"]; !ok {
		return nil, errors.New("backend passphrase secret required")
	}
	return auto.NewLocalWorkspace(ctx, auto.WorkDir(filepath.Join(e.Workspace, "program")), auto.EnvVars(env), auto.Pulumi(command{execution: e, environment: env}))
}

// stack selects the owner's checkpoint and writes only disposable stack configuration.
func stack(ctx context.Context, e iac.Execution, create bool) (auto.Stack, error) {
	if err := restoreEncryptionSalt(e); err != nil {
		return auto.Stack{}, err
	}
	ws, err := workspace(ctx, e)
	if err != nil {
		return auto.Stack{}, err
	}
	var s auto.Stack
	revision, revisionErr := (Engine{}).Revision(e)
	if revisionErr != nil {
		return auto.Stack{}, revisionErr
	}
	if create && revision == "absent" {
		s, err = auto.NewStack(ctx, stackName(e), ws)
	} else {
		s, err = auto.SelectStack(ctx, stackName(e), ws)
	}
	if err != nil {
		return s, errors.New("pulumi stack unavailable")
	}
	project, err := projectName(e)
	if err != nil {
		return s, err
	}
	plaintext, secrets, err := buildStackConfig(project, e)
	if err != nil {
		return s, err
	}
	if len(plaintext) > 0 {
		if err = s.SetAllConfig(ctx, plaintext); err != nil {
			return s, errors.New("pulumi configuration failed")
		}
	}
	if len(secrets) > 0 {
		keys := make([]string, 0, len(secrets))
		for k := range secrets {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		cmd := ws.PulumiCommand()
		workDir := filepath.Join(e.Workspace, "program")
		for _, k := range keys {
			if _, _, _, err = cmd.Run(ctx, workDir, strings.NewReader(secrets[k]), nil, nil, nil, "config", "set", "--stack", stackName(e), "--secret", k); err != nil {
				return s, errors.New("pulumi secret configuration failed")
			}
		}
	}
	return s, nil
}

var (
	pulumiProjectNamePattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	pulumiVariableNamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)
)

// projectName extracts and validates the project name from the pinned Pulumi.yaml file.
func projectName(e iac.Execution) (string, error) {
	raw, err := os.ReadFile(filepath.Join(e.Workspace, "program", "Pulumi.yaml"))
	if err != nil {
		return "", errors.New("pulumi project file unreadable")
	}
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		// Require top-level `name:` without leading indentation.
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		if !strings.HasPrefix(trimmed, "name:") {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(trimmed, "name:"))
		if idx := strings.Index(value, " #"); idx >= 0 {
			value = strings.TrimSpace(value[:idx])
		}
		if len(value) >= 2 && ((value[0] == '"' && value[len(value)-1] == '"') || (value[0] == '\'' && value[len(value)-1] == '\'')) {
			value = value[1 : len(value)-1]
		}
		if !pulumiProjectNamePattern.MatchString(value) {
			return "", errors.New("invalid pulumi project name")
		}
		return value, nil
	}
	return "", errors.New("missing pulumi project name")
}

// buildStackConfig validates variable names, qualifies every key into the project namespace,
// and separates secret inputs so they are never placed on process argv.
func buildStackConfig(project string, e iac.Execution) (auto.ConfigMap, map[string]string, error) {
	if !pulumiProjectNamePattern.MatchString(project) {
		return nil, nil, errors.New("invalid pulumi project name")
	}
	plaintext := auto.ConfigMap{}
	secrets := map[string]string{}
	for k, v := range e.Variables {
		if !pulumiVariableNamePattern.MatchString(k) {
			return nil, nil, errors.New("invalid pulumi variable name")
		}
		qualified := project + ":" + k
		if e.SecretVariables[k] {
			secrets[qualified] = v
		} else {
			plaintext[qualified] = auto.ConfigValue{Value: v}
		}
	}
	return plaintext, secrets, nil
}

// Plan stores the actual native update plan and exposes only aggregate operation counts.
func (Engine) Plan(ctx context.Context, e iac.Execution) ([]byte, []string, error) {
	// Keep read-only Plan from mutating persistent e.Backend when the stack does not yet exist.
	planExec := e
	revision, err := (Engine{}).Revision(e)
	if err != nil {
		return nil, nil, err
	}
	if revision == "absent" {
		previewBackend := filepath.Join(e.Workspace, "preview-backend")
		if err := os.MkdirAll(previewBackend, 0700); err != nil {
			return nil, nil, err
		}
		planExec.Backend = previewBackend
	}
	s, err := stack(ctx, planExec, true)
	if err != nil {
		return nil, nil, err
	}
	path := filepath.Join(e.Workspace, "saved-plan.json")
	result, err := s.Preview(ctx, optpreview.Plan(path))
	if err != nil {
		return nil, nil, errors.New("pulumi constrained preview failed")
	}
	counts := result.ChangeSummary
	summary := fmt.Sprintf("Resources: create %d, update %d, delete %d, replace %d, unchanged %d. Costs and exposure are not inferred.", counts["create"], counts["update"], counts["delete"], counts["replace"], counts["same"])
	raw, err := os.ReadFile(path)
	return raw, []string{summary}, err
}

// Apply supplies the saved update plan; enforcement is incremental, not transactional.
func (Engine) Apply(ctx context.Context, e iac.Execution, saved []byte) error {
	s, err := stack(ctx, e, true)
	if err != nil {
		return err
	}
	path := filepath.Join(e.Workspace, "saved-plan.json")
	if err = os.WriteFile(path, saved, 0600); err != nil {
		return err
	}
	_, err = s.Up(ctx, optup.Plan(path))
	if err != nil {
		return errors.New("pulumi constrained update failed; effects may be partial")
	}
	return nil
}

// Outputs reads recorded outputs and preserves the engine's secret bit.
func (Engine) Outputs(ctx context.Context, e iac.Execution) (iac.Outputs, error) {
	out := iac.Outputs{Public: map[string]string{}, Private: map[string]string{}}
	s, err := stack(ctx, e, false)
	if err != nil {
		return out, err
	}
	values, err := s.Outputs(ctx)
	if err != nil {
		return out, errors.New("pulumi output read failed")
	}
	for name, value := range values {
		encoded, err := encode(value.Value)
		if err != nil {
			return out, err
		}
		if value.Secret {
			out.Private[name] = encoded
		} else {
			out.Public[name] = encoded
		}
	}
	return out, nil
}

// encode retains native strings and serializes structured binding values explicitly.
func encode(value any) (string, error) {
	if s, ok := value.(string); ok {
		return s, nil
	}
	raw, err := json.Marshal(value)
	return string(raw), err
}

// Revision hashes the stable checkpoint and excludes transient locks and history files.
func (Engine) Revision(e iac.Execution) (string, error) {
	root := filepath.Join(e.Backend, ".pulumi", "stacks")
	sum := sha256.New()
	found := false
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if os.IsNotExist(walkErr) {
			return nil
		}
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Name() != stackName(e)+".json" && entry.Name() != stackName(e)+".json.gz" {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum.Write(raw)
		found = true
		return nil
	})
	if err != nil {
		return "", err
	}
	if !found {
		return "absent", nil
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// version verifies the actual executable before exposing a fixed Automation API version contract.
func version(ctx context.Context, e iac.Execution) error {
	raw, err := e.Installed.Bundle.Run(ctx, "pulumi", []string{"version"}, filepath.Join(e.Workspace, "program"), map[string]string{"PULUMI_SKIP_UPDATE_CHECK": "true"})
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(raw)) != "v3.142.0" {
		return errors.New("unsupported pinned pulumi version")
	}
	return nil
}

// restoreEncryptionSalt uses the durable native checkpoint's passphrase provider identity.
// Recreating a workspace with a new salt would make the approved saved plan undecryptable.
func restoreEncryptionSalt(e iac.Execution) error {
	root := filepath.Join(e.Backend, ".pulumi", "stacks")
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if os.IsNotExist(walkErr) {
			return nil
		}
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || (entry.Name() != stackName(e)+".json" && entry.Name() != stackName(e)+".json.gz") {
			return nil
		}
		var raw []byte
		var err error
		if strings.HasSuffix(entry.Name(), ".gz") {
			f, openErr := os.Open(path)
			if openErr != nil {
				return openErr
			}
			gz, gzErr := gzip.NewReader(f)
			if gzErr != nil {
				f.Close()
				return gzErr
			}
			raw, err = io.ReadAll(io.LimitReader(gz, 64<<20))
			closeGzErr := gz.Close()
			f.Close()
			if err == nil {
				err = closeGzErr
			}
		} else {
			raw, err = os.ReadFile(path)
		}
		if err != nil {
			return err
		}
		var checkpoint struct {
			Checkpoint struct {
				Latest struct {
					Secrets struct {
						Type  string `json:"type"`
						State struct {
							Salt string `json:"salt"`
						} `json:"state"`
					} `json:"secrets_providers"`
				} `json:"Latest"`
			} `json:"checkpoint"`
		}
		if json.Unmarshal(raw, &checkpoint) != nil {
			return errors.New("invalid native pulumi checkpoint")
		}
		provider := checkpoint.Checkpoint.Latest.Secrets
		if provider.Type != "passphrase" || provider.State.Salt == "" {
			return errors.New("unsupported native secrets provider")
		}
		settings, _ := json.Marshal(map[string]string{"encryptionsalt": provider.State.Salt})
		return os.WriteFile(filepath.Join(e.Workspace, "program", "Pulumi."+stackName(e)+".yaml"), settings, 0600)
	})
}
