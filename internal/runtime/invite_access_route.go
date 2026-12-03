package runtime

import (
	"strings"

	"hostlier/internal/appaccess"
	"hostlier/internal/config"
	"hostlier/internal/model"
)

// withInviteAccess puts a forward-auth check in front of an invite-only app's route.
// All decisions stay in the controller; a controller error stops the chain, so the edge fails closed.
func withInviteAccess(route map[string]any, spec model.Project, controller string) (map[string]any, error) {
	if !model.InviteOnly(spec) {
		return route, nil
	}
	parsed, err := config.ParseRoute(spec.Route, nil, "")
	if err != nil {
		return nil, err
	}
	base := parsed.Path
	prefix := strings.TrimSuffix(base, "/") + appaccess.PathPrefix
	identity := map[string]any{"request": map[string]any{"set": map[string]any{appaccess.AppHeader: []string{spec.Name}, appaccess.BaseHeader: []string{base}}}}
	pages := []any{}
	if base != "/" {
		pages = append(pages, map[string]any{"handler": "rewrite", "strip_path_prefix": base})
	}
	pages = append(pages, map[string]any{"handler": "reverse_proxy", "upstreams": []any{map[string]any{"dial": controller}}, "headers": identity})
	check := map[string]any{
		"handler":   "reverse_proxy",
		"upstreams": []any{map[string]any{"dial": controller}},
		"rewrite":   map[string]any{"method": "GET", "uri": appaccess.CheckPath},
		"headers":   identity,
		"handle_response": []any{
			map[string]any{"match": map[string]any{"status_code": []int{2}}, "routes": []any{}},
			map[string]any{"routes": []any{map[string]any{"handle": []any{map[string]any{"handler": "static_response", "status_code": 302, "headers": map[string]any{"Location": []string{prefix + "?next={http.request.uri}"}}}}}}},
		},
	}
	guarded := append([]any{check}, route["handle"].([]any)...)
	route["handle"] = []any{map[string]any{"handler": "subroute", "routes": []any{
		map[string]any{"match": []any{map[string]any{"host": []string{parsed.Hostname}, "path": []string{prefix + "*"}}}, "handle": pages, "terminal": true},
		map[string]any{"handle": guarded, "terminal": true},
	}}}
	return route, nil
}

// inviteAccessEdgeRoute is the direct Caddy renderer; the nginx gateway keeps its own renderer and rejects invite-only apps.
func (r *Runtime) inviteAccessEdgeRoute(a appRecord) (map[string]any, error) {
	route, err := applicationEdgeRoute(a)
	if err != nil {
		return nil, err
	}
	return withInviteAccess(route, a.Spec, r.options.ControllerUpstream)
}
