package runtime

import "hostlier/internal/model"

// hasContainerSecurity reports whether the primary or any sidecar declares confinement requirements.
func hasContainerSecurity(p model.Project) bool {
	if p.Security != nil {
		return true
	}
	for _, member := range p.Sidecars {
		if member.Security != nil {
			return true
		}
	}
	return false
}
