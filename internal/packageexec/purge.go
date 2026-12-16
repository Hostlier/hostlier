package packageexec

import (
	"context"
	"errors"
	"time"

	"hostlier/pkg/workflow"
)

// PurgePinned dispatches only a previously approved PostgreSQL cleanup to the exact reviewed executable.
func (r Runner) PurgePinned(ctx context.Context, req workflow.Request, digest string) error {
	// Never allow a project to select an arbitrary cleanup binary or an unpinned version.
	if req.Step.Package != "postgres" || req.Step.Config["dropOnPurge"] != true || req.Step.Config["mode"] != "new-database" || len(digest) != 64 || len(req.Previous) == 0 {
		return errors.New("invalid package purge request")
	}
	req.Action = "purge"
	response, _, err := r.invoke(ctx, req, digest, 2*time.Minute)
	// Empty, mixed and old protocol responses never count as deletion.
	if err != nil || !response.Purged || response.Prepared != nil || response.Result != nil || response.Inspection != nil {
		return errors.New("package purge failed")
	}
	return nil
}
