package runtime

import (
	"hostlier/internal/config"
	"hostlier/internal/model"
)

// validateReplicas rejects unsupported scheduling and storage before runtime mutation.
func validateReplicas(spec model.Project, backend string) error {
	// Direct adapter callers must honor the same idle policy as deployment plans.
	if spec.SleepAfter != "" {
		// Validate idle constraints before creating or stopping any runtime object.
		if _, err := config.ValidateProject(spec); err != nil {
			return err
		}
	}
	if spec.Autoscaling != nil && backend != "k3s" {
		return model.Err("AUTOSCALING_RUNTIME", "Autoscaling requires k3s")
	}
	count := model.DesiredReplicas(spec)
	// Negative counts never represent a valid desired state.
	if count < 0 {
		return model.Err("REPLICAS", "Replicas must be zero or greater")
	}
	// Local persistent storage has no multi-writer concurrency capability.
	if count > 1 && model.HasVolumes(spec) {
		return model.Err("REPLICAS", "Persistent volumes support only one replica")
	}
	return nil
}

// zeroLifecycle prevents lifecycle commands from silently changing approved scaling intent.
func zeroLifecycle(spec model.Project, action string) bool {
	return model.DesiredReplicas(spec) == 0 && (action == "start" || action == "restart")
}
