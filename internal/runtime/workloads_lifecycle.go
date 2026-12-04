package runtime

import (
	"context"
	"strconv"

	"hostlier/internal/model"
)

// ComponentLogs selects a container only from the retained group specification.
func (k *K3s) ComponentLogs(ctx context.Context, name, component string) (string, error) {
	s, err := k.base.read()
	// Missing metadata cannot authorize a Kubernetes log read.
	if err != nil {
		return "", err
	}
	app, ok := s.Apps[name]
	// Validate component membership before constructing kubectl arguments.
	if !ok || app.Spec.Sidecars[component].Name == "" {
		return "", model.Err("NOT_FOUND", "Component not found")
	}
	raw, err := k.run(ctx, []string{"logs", "deployment/" + app.RuntimeID, "-n", k.namespace(name), "-c", component, "--tail=" + strconv.Itoa(model.LogTail(ctx)), "--limit-bytes=" + strconv.Itoa(65536)}, nil)
	return string(raw), err
}
