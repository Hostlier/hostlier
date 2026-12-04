package runtime

import (
	"context"
	"hostlier/internal/model"
)

// finishPendingDrain restores the committed route before stopping retained source capacity.
func (r *Runtime) finishPendingDrain(ctx context.Context, s state, name string, drain func() error) error {
	app := s.Apps[name]
	// Never interpret a corrupt self-reference as permission to stop the active workload.
	if app.PreviousRuntimeID == app.RuntimeID {
		return model.Err("DRAIN_PENDING", "Invalid retained source identity; inspect runtime ownership")
	}
	// Restore the committed edge after a possible crash between cutover and source shutdown.
	if err := r.caddy(ctx, s); err != nil {
		return err
	}
	// Running capacity must still serve its verified route before the old source stops.
	if app.Status == "running" && model.DesiredReplicas(app.Spec) > 0 {
		// Certificate or route failure preserves source capacity and its recovery marker.
		var err error
		if model.Relayed(app.Spec) {
			err = r.relayLoopbackProbeReady(ctx, app.URL, false)
		} else {
			err = r.publicReady(ctx, app.URL)
		}
		if err != nil {
			return err
		}
	}
	// Verify source ownership immediately before graceful shutdown.
	if err := drain(); err != nil {
		return err
	}
	app.PreviousRuntimeID = ""
	s.Apps[name] = app
	return r.save(s)
}

// recoverDrain completes a committed Kubernetes cutover before a fresh version can replace its marker.
func (d *k3sDeployment) recoverDrain() error {
	// Ordinary deployments have no retained source shutdown to reconcile.
	if d.old.PreviousRuntimeID == "" {
		return nil
	}
	k := d.runtime
	current, err := k.get(d.ctx, "deployment", d.old.RuntimeID, d.namespace)
	// Source retirement requires independently verified current application ownership.
	if err != nil {
		return err
	}
	// A replacement from another owner cannot authorize retiring this app's source.
	if !k.ownsApplication(current, d.spec.Name) {
		return model.Err("OWNERSHIP", "Replacement deployment ownership unavailable")
	}
	// Positive committed capacity must be ready before its fallback source is retired.
	if d.old.Status == "running" && model.DesiredReplicas(d.old.Spec) > 0 {
		// Failed rollout observation leaves the durable source marker untouched.
		if err = k.ready(d.ctx, d.namespace, d.old.RuntimeID); err != nil {
			return err
		}
	}
	// Only the completed drain may clear the previous source identity.
	if err = k.base.finishPendingDrain(d.ctx, d.s, d.spec.Name, d.stopPendingSource); err != nil {
		return err
	}
	d.old = d.s.Apps[d.spec.Name]
	return nil
}

// ownsApplication verifies both the server and application labels of a Kubernetes object.
func (k *K3s) ownsApplication(object map[string]any, name string) bool {
	metadata, _ := object["metadata"].(map[string]any)
	labels, _ := metadata["labels"].(map[string]any)
	return k.owned(object) && labels["io.hostlier.app"] == name
}

// stopPendingSource checks retained Kubernetes ownership immediately before scaling it to zero.
func (d *k3sDeployment) stopPendingSource() error {
	k := d.runtime
	source, err := k.get(d.ctx, "deployment", d.old.PreviousRuntimeID, d.namespace)
	// An absent version has no remaining source replicas to retire.
	if err != nil || source == nil {
		return err
	}
	// Never scale an object whose ownership changed after the original cutover.
	if !k.ownsApplication(source, d.spec.Name) {
		return model.Err("OWNERSHIP", "Retained source deployment is not owned by this application")
	}
	return k.drain(d.ctx, d.namespace, d.old.PreviousRuntimeID)
}
