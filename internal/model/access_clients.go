package model

import "slices"

// Access client kinds: browsers carry the session cookie, machine clients send an access token.
const (
	AccessClientBrowser = "browser"
	AccessClientToken   = "token"
)

// AccessGRPC reports whether a routed endpoint speaks native gRPC, which cannot follow a sign-in redirect.
func AccessGRPC(route Project) bool {
	e := route.Endpoint
	return e != nil && (e.GRPC != nil || e.Protocol == "grpc" || e.Protocol == "grpcs")
}

// AccessClients resolves which credentials one routed endpoint of an invite-only app accepts.
// app is the deployed project and route one entry of EndpointProjects(app).
// Browsers are dropped for gRPC because a redirect to an HTML page can never succeed there.
func AccessClients(app, route Project) []string {
	if app.Access == nil {
		return nil
	}
	clients := app.Access.Clients
	if len(clients) == 0 {
		if app.Kind == "" && !HasTrafficPolicy(route.Endpoint) && !AccessGRPC(route) {
			return []string{AccessClientBrowser}
		}
		return []string{AccessClientToken}
	}
	out := []string{}
	for _, client := range []string{AccessClientBrowser, AccessClientToken} {
		if slices.Contains(clients, client) && !(client == AccessClientBrowser && AccessGRPC(route)) {
			out = append(out, client)
		}
	}
	return out
}

// AccessAllowsBrowser reports whether unauthenticated visitors of a route are sent to the sign-in page.
func AccessAllowsBrowser(app, route Project) bool {
	return slices.Contains(AccessClients(app, route), AccessClientBrowser)
}
