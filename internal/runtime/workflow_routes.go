package runtime

import (
	"context"

	"hostlier/internal/model"
)

// PublishRoute registers a route-only HTTPS edge rule forwarding to a controller-managed loopback upstream.
func (r *Runtime) PublishRoute(ctx context.Context, spec model.Project, upstream string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, err := r.read()
	// Fail closed when persisted runtime edge state cannot be read.
	if err != nil {
		return err
	}
	// Initialize the persisted route map when edge state is empty.
	if s.Apps == nil {
		s.Apps = map[string]appRecord{}
	}
	// Ensure the mirrored primary Route carries the workflow API route for edge renderers.
	if spec.Route == "" && spec.API != nil {
		spec.Route = spec.API.Route
	}
	s.Apps[spec.Name] = appRecord{Name: spec.Name, Status: "running", Upstream: upstream, Spec: spec}
	// Publish to Caddy or Nginx before committing runtime edge state.
	if err := r.caddy(ctx, s); err != nil {
		return err
	}
	return r.save(s)
}

// RemoveRoute withdraws a previously published route-only HTTPS edge rule.
func (r *Runtime) RemoveRoute(ctx context.Context, name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, err := r.read()
	// Fail closed when persisted runtime edge state cannot be read.
	if err != nil {
		return err
	}
	// Treat removing an absent route as an idempotent no-op.
	if _, exists := s.Apps[name]; !exists {
		return nil
	}
	delete(s.Apps, name)
	// Reload Caddy or Nginx before updating persisted edge state.
	if err := r.caddy(ctx, s); err != nil {
		return err
	}
	return r.save(s)
}

// PublishRoute delegates route-only HTTPS edge publication on K3s hosts to the shared edge runtime.
func (k *K3s) PublishRoute(ctx context.Context, spec model.Project, upstream string) error {
	return k.base.PublishRoute(ctx, spec, upstream)
}

// RemoveRoute delegates route-only HTTPS edge removal on K3s hosts to the shared edge runtime.
func (k *K3s) RemoveRoute(ctx context.Context, name string) error {
	return k.base.RemoveRoute(ctx, name)
}
