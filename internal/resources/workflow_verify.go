package resources

import (
	"context"
	"hostlier/internal/model"
	"strings"
)

// VerifyWorkflow authenticates the owned Kubernetes engine without applying manifests.
func (m *K3sManager) VerifyWorkflow(ctx context.Context, name string, c model.ResourceCredentials) error {
	_, err := m.Status(ctx, name)
	// Ownership must be established before running authenticated health checks.
	if err != nil {
		return err
	}
	item, err := m.find(name)
	// Persistent metadata must agree with the owned observed workload.
	if err != nil {
		return err
	}
	out, err := m.protocol(ctx, item, c)
	return verifiedProtocol(item.Type, out, err)
}

// verifiedProtocol permits publication after one current authenticated observation, without readiness polling.
func verifiedProtocol(engine string, out []byte, err error) error {
	// Failed authentication or unavailable engines cannot establish completed ownership.
	if err != nil {
		return err
	}
	// Redis must actually acknowledge the authenticated health command.
	if engine == "redis" && strings.TrimSpace(string(out)) != "PONG" {
		return model.Err("RESOURCE_READINESS", "Resource did not authenticate")
	}
	return nil
}
