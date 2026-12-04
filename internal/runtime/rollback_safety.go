package runtime

import "context"

// releaseRollbackCandidate waits for all candidate pods before restoring the source PVC writer.
func (d *k3sDeployment) releaseRollbackCandidate(ctx context.Context) error {
	// An idempotent replay may reference the current committed active workload.
	if d.hasOld && d.old.RuntimeID == d.version {
		return nil
	}
	k := d.runtime
	// Deletion failure must preserve the journal and cannot authorize source reactivation.
	if err := k.remove(ctx, "deployment", d.version, d.namespace); err != nil {
		return err
	}
	// Deployment deletion can precede asynchronous pod termination on a local-path volume.
	if _, err := k.run(ctx, []string{"wait", "--for=delete", "pods", "-n", d.namespace, "-l", "io.hostlier.version=" + d.version, "--timeout=60s"}, nil); err != nil {
		return err
	}
	return k.remove(ctx, "secret", d.version, d.namespace)
}

// rollbackCandidate waits for candidate pods before restoring v1 or any stopped single-writer v2 source.
func (d *k3sDeployment) rollbackCandidate(ctx context.Context) bool {
	// Stopped volume writers require authoritative candidate pod deletion before source reactivation.
	if d.spec.Version == 1 || d.oldStopped {
		return d.releaseRollbackCandidate(ctx) == nil
	}
	// Preserve the independent workload-group cleanup implementation for stateless v2 candidates.
	if !d.hasOld || d.old.RuntimeID != d.version {
		_ = d.runtime.remove(ctx, "deployment", d.version, d.namespace)
		_ = d.runtime.remove(ctx, "secret", d.version, d.namespace)
	}
	return true
}
