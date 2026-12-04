package runtime

import "hostlier/internal/model"

// usageRecord retrieves only a retained active application's approved desired settings.
func (r *Runtime) usageRecord(name string) (appRecord, model.Usage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state, err := r.read()
	// Unreadable durable ownership state cannot authorize runtime observation.
	if err != nil {
		return appRecord{}, model.Usage{}, err
	}
	app, ok := state.Apps[name]
	// Deleted or unknown applications have no live workload metrics endpoint.
	if !ok {
		return app, model.Usage{}, model.Err("APP_NOT_FOUND", "Application not found")
	}
	usage := model.Usage{Limits: app.Spec.Resources, DesiredReplicas: model.DesiredReplicas(app.Spec), Status: app.Status}
	// The effective desired capacity of a sleeping service is zero.
	if app.IdleSleeping {
		usage.DesiredReplicas = 0
	}
	return app, usage, nil
}
