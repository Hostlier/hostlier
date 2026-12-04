// Package resources provisions private, owned built-in database instances.
package resources

import (
	"context"
	"errors"
	"regexp"
	"time"

	"hostlier/internal/config"
	"hostlier/internal/model"
)

const MaxBackupBytes = 64 << 20

var Images = map[string]string{
	"postgres": "postgres@sha256:23e88eb049fd5d54894d70100df61d38a49ed97909263f79d4ff4c30a5d5fca2",
	"redis":    "redis@sha256:02419de7eddf55aa5bcf49efb74e88fa8d931b4d77c07eff8a6b2144472b6952",
	"neo4j":    "neo4j@sha256:5878e533971f2fee1ce27cf51eb173cfd7d833c4038089f128a315bcc4b3414e",
}

// Options selects the backend, private transport and bounded health behavior.
type Options struct {
	OnDiagnostic                                       func(string)
	Type, StateDir, SocketPath, K3sCommand, Kubeconfig string
	KubeRun                                            func(context.Context, []string, []byte) ([]byte, error)
	HealthTimeout                                      time.Duration
}

// record persists a resource together with its owned data and engine specification.
type record struct {
	RecoveryFence string `json:"recoveryFence,omitempty"`
	model.Resource
	Spec                 model.ResourceSpec `json:"spec"`
	Volume               string             `json:"volume"`
	StorageQuotaEnforced bool               `json:"storageQuotaEnforced"`
}

var resourceName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
var storageSize = regexp.MustCompile(`^[1-9][0-9]*(Mi|Gi|Ti)$`)

// New selects and configures the Kubernetes resource backend.
func New(options Options) (model.ResourceManager, error) {
	// Restored staging metadata cannot silently change existing resource ownership namespaces.
	if err := model.ValidateRecoveryLocation(options.StateDir); err != nil {
		return nil, err
	}
	if options.Type == "" {
		options.Type = "k3s"
	}
	if options.Type == "docker" {
		return nil, model.Err("UNSUPPORTED_RESOURCES", "Docker runtime was removed; use k3s (migrate existing Docker servers on v0.1.17 before upgrading)")
	}
	if options.Type != "k3s" {
		return nil, model.Err("UNSUPPORTED_RESOURCES", "Unsupported resource backend; only k3s is supported")
	}
	// Resolve the private Hostlier state directory when none is provided.
	if options.StateDir == "" {
		options.StateDir = "/var/lib/hostlier"
	}
	// Apply the default bound for authenticated resource readiness.
	if options.HealthTimeout == 0 {
		options.HealthTimeout = 3 * time.Minute
	}
	return newK3s(options)
}

// normalize validates engine identity, storage quantity and pinned image digest.
func normalize(spec model.ResourceSpec) (model.ResourceSpec, error) {
	if !resourceName.MatchString(spec.Name) {
		return spec, model.Err("INVALID_RESOURCE", "Invalid resource name")
	}
	if _, ok := Images[spec.Type]; !ok {
		return spec, model.Err("INVALID_RESOURCE", "Unsupported resource type")
	}
	if spec.Storage == "" {
		spec.Storage = "1Gi"
	}
	if !storageSize.MatchString(spec.Storage) || !config.ValidSize(spec.Storage) {
		return spec, model.Err("INVALID_RESOURCE", "Invalid resource storage size")
	}
	if spec.Image == "" {
		spec.Image = Images[spec.Type]
	}
	if !supportedDatabaseImage(spec) {
		return spec, model.Err("INVALID_RESOURCE", "Built-in resources use pinned reviewed images")
	}
	return spec, nil
}

// validateCredentials rejects credentials that violate the engine authentication contract.
func validateCredentials(kind string, c model.ResourceCredentials) error {
	expected := "hostlier"
	// Require the Neo4j image authentication username for this engine.
	if kind == "neo4j" {
		expected = "neo4j"
	}
	if c.Username != expected || c.Database != "app" || !regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`).MatchString(c.Password) {
		return model.Err("RESOURCE_CREDENTIALS", "Protected generated resource credentials required")
	}
	return nil
}

// authEnv supplies engine credentials through environment entries rather than arguments.
func authEnv(kind string, c model.ResourceCredentials) []string {
	if kind == "postgres" {
		return []string{"PGPASSWORD=" + c.Password}
	}
	if kind == "redis" {
		return []string{"REDISCLI_AUTH=" + c.Password}
	}
	return []string{"NEO4J_PASSWORD=" + c.Password}
}

// wait pauses polling while allowing context cancellation.
func wait(ctx context.Context, period time.Duration) error {
	timer := time.NewTimer(period)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// code checks whether an error carries a specific structured model error code.
func code(err error, value string) bool {
	var e *model.Error
	return errors.As(err, &e) && e.Code == value
}

// supportedDatabaseImage accepts only the shipped default or a separately validated immutable upgrade target.
func supportedDatabaseImage(spec model.ResourceSpec) bool {
	return spec.Image == "" || spec.Image == Images[spec.Type] || model.ApprovedDatabaseImage(spec.Type, spec.Image)
}
