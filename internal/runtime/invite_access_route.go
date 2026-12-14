package runtime

import (
	"strings"

	"hostlier/internal/appaccess"
	"hostlier/internal/config"
	"hostlier/internal/model"
)

// withInviteAccess puts a forward-auth check in front of an invite-only app's route.
// All decisions stay in the controller; a controller error stops the chain, so the edge fails closed.
// Traffic-policy routes get the check only on allowed rules, so denials stay exactly as before.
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
	check := map[string]any{
		"handler":   "reverse_proxy",
		"upstreams": []any{map[string]any{"dial": controller}},
		"rewrite":   map[string]any{"method": "GET", "uri": appaccess.CheckPath},
		"headers":   identity,
		"handle_response": []any{
			map[string]any{"match": map[string]any{"status_code": []int{2}}, "routes": []any{}},
			map[string]any{"routes": []any{map[string]any{"handle": []any{unauthenticatedResponse(spec, prefix)}}}},
		},
	}
	var pages map[string]any
	// gRPC paths cannot serve HTML; HTTP token-only routes keep the pages so invitees can manage tokens.
	if !model.AccessGRPC(spec) {
		handles := []any{}
		if base != "/" {
			handles = append(handles, map[string]any{"handler": "rewrite", "strip_path_prefix": base})
		}
		handles = append(handles, map[string]any{"handler": "reverse_proxy", "upstreams": []any{map[string]any{"dial": controller}}, "headers": identity})
		pages = map[string]any{"match": []any{map[string]any{"host": []string{parsed.Hostname}, "path": []string{prefix + "*"}}}, "handle": handles, "terminal": true}
	}
	if model.HasTrafficPolicy(spec.Endpoint) && policySubroute(route) != nil {
		return guardPolicyRoute(route, check, pages), nil
	}
	guarded := append([]any{check, stripAccessCredentials()}, route["handle"].([]any)...)
	routes := []any{}
	if pages != nil {
		routes = append(routes, pages)
	}
	route["handle"] = []any{map[string]any{"handler": "subroute", "routes": append(routes, map[string]any{"handle": guarded, "terminal": true})}}
	return route, nil
}

// guardPolicyRoute prefixes every allowed rule with the check; the final unmatched rule is the denial.
func guardPolicyRoute(route, check, pages map[string]any) map[string]any {
	subroute := policySubroute(route)
	rules := subroute["routes"].([]any)
	out := []any{}
	if pages != nil {
		out = append(out, pages)
	}
	for i, raw := range rules {
		rule := raw.(map[string]any)
		if i < len(rules)-1 {
			rule["handle"] = append([]any{check, stripAccessCredentials()}, rule["handle"].([]any)...)
		}
		out = append(out, rule)
	}
	subroute["routes"] = out
	return route
}

// policySubroute returns the rule list of a policy route, or nil when it was replaced (for example scaled to zero).
func policySubroute(route map[string]any) map[string]any {
	handles, _ := route["handle"].([]any)
	if len(handles) != 1 {
		return nil
	}
	subroute, _ := handles[0].(map[string]any)
	if subroute["handler"] != "subroute" {
		return nil
	}
	if _, ok := subroute["routes"].([]any); !ok {
		return nil
	}
	return subroute
}

// unauthenticatedResponse redirects browsers to sign in; gRPC gets UNAUTHENTICATED and other machine clients 401.
func unauthenticatedResponse(spec model.Project, prefix string) map[string]any {
	switch {
	case model.AccessGRPC(spec):
		return map[string]any{"handler": "static_response", "status_code": 200, "headers": map[string]any{"Content-Type": []string{"application/grpc"}, "Grpc-Status": []string{"16"}, "Grpc-Message": []string{"Hostlier access token required"}}}
	case !model.AccessAllowsBrowser(spec, spec):
		return map[string]any{"handler": "static_response", "status_code": 401, "headers": map[string]any{"Content-Type": []string{"application/json"}, "Www-Authenticate": []string{"Bearer"}}, "body": `{"error":"ACCESS_REQUIRED","message":"A valid Hostlier access token is required"}`}
	}
	return map[string]any{"handler": "static_response", "status_code": 302, "headers": map[string]any{"Location": []string{prefix + "?next={http.request.uri}"}}}
}

// inviteAccessEdgeRoute wraps the direct Caddy application route with the invite-only access check.
func (r *Runtime) inviteAccessEdgeRoute(a appRecord) (map[string]any, error) {
	route, err := applicationEdgeRoute(a)
	if err != nil {
		return nil, err
	}
	return withInviteAccess(route, a.Spec, r.options.ControllerUpstream)
}

// stripAccessCredentials runs after the access check so Hostlier tokens and invite session cookies never reach the app.
// Other Authorization values and application cookies pass through unchanged.
func stripAccessCredentials() map[string]any {
	return map[string]any{"handler": "subroute", "routes": []any{
		map[string]any{"handle": []any{map[string]any{"handler": "headers", "request": map[string]any{
			"delete": []string{"Hostlier-Access-Token"},
			"replace": map[string]any{
				"Cookie": []any{
					map[string]any{"search_regexp": `(?:^|;\s*)hostlier_access_[^=;\s]+=[^;]*`, "replace": ""},
					map[string]any{"search_regexp": `^;\s*`, "replace": ""},
				},
			},
		}}}},
		map[string]any{"match": []any{map[string]any{"header_regexp": map[string]any{"Authorization": map[string]any{"pattern": `(?i)^\s*bearer\s+hla_`}}}}, "handle": []any{map[string]any{"handler": "headers", "request": map[string]any{"delete": []string{"Authorization"}}}}},
	}}
}
