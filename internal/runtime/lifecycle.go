package runtime

import "hostlier/internal/model"

// healthPath supplies the root readiness probe when a project has no explicit path.
func healthPath(spec model.Project) string {
	// Use the explicit approved probe path when one was declared.
	if spec.Health != nil && spec.Health.Path != "" {
		return spec.Health.Path
	}
	return "/"
}
