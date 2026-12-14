package nginx

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"

	"hostlier/internal/appaccess"
	"hostlier/internal/model"
)

var (
	locationOpen = regexp.MustCompile(`(location [^{]+\{)`)
	safeBase     = regexp.MustCompile(`^/[A-Za-z0-9._~/-]*$`)
	safeAppName  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
)

// Unauthenticated responses per client kind. gRPC clients need a trailers-only status, never a redirect.
const (
	grpcUnauthenticated  = "default_type application/grpc; add_header grpc-status 16 always; add_header grpc-message 'Hostlier access token required' always; return 200;"
	tokenUnauthenticated = `default_type application/json; add_header WWW-Authenticate Bearer always; return 401 '{"error":"ACCESS_REQUIRED","message":"A valid Hostlier access token is required"}';`
)

// inviteAccessLocations guards every location of an invite-only route with auth_request against the controller.
// A failing or unreachable controller yields 500 from auth_request, so the edge fails closed.
func inviteAccessLocations(route Route, base, rendered string) (string, error) {
	if !model.InviteOnly(route.Project) {
		return rendered, nil
	}
	head, guard, err := inviteAccessGuard(route, base)
	if err != nil {
		return "", err
	}
	return head + guardLocations(rendered, guard), nil
}

// guardLocations prepends the access check to each location block in rendered.
func guardLocations(rendered, guard string) string {
	// Literal insert: guard contains nginx $variables that a regexp template would expand.
	return locationOpen.ReplaceAllStringFunc(rendered, func(open string) string { return open + " " + guard })
}

// inviteAccessGuard renders the internal check, the unauthenticated response and, for HTTP routes,
// the sign-in pages, and returns the directive that each protected location must start with.
func inviteAccessGuard(route Route, base string) (string, string, error) {
	app := route.Project.Name
	if !safeAppName.MatchString(app) || !safeBase.MatchString(base) {
		return "", "", fmt.Errorf("invalid invite-only route")
	}
	if err := validUpstream(route.Controller); err != nil {
		return "", "", err
	}
	// Several endpoints of one app may share a host; per-base names keep their locations distinct.
	suffix := ""
	if base != "/" {
		sum := sha256.Sum256([]byte(base))
		suffix = "_" + hex.EncodeToString(sum[:4])
	}
	check := "/.hostlier-access-check/" + app + suffix
	named := "@hostlier_access_" + app + suffix
	prefix := strings.TrimSuffix(base, "/") + appaccess.PathPrefix
	identity := fmt.Sprintf("proxy_set_header Host $host; proxy_set_header %s %s; proxy_set_header %s %s;", appaccess.AppHeader, app, appaccess.BaseHeader, base)
	grpc := model.AccessGRPC(route.Project)
	response := fmt.Sprintf("return 302 %s?next=$request_uri;", prefix)
	switch {
	case grpc:
		response = grpcUnauthenticated
	case !model.AccessAllowsBrowser(route.Project, route.Project):
		response = tokenUnauthenticated
	}
	head := fmt.Sprintf(" location = %s { internal; proxy_pass http://%s%s; proxy_pass_request_body off; proxy_set_header Content-Length \"\"; %s }\n", check, route.Controller, appaccess.CheckPath, identity) +
		fmt.Sprintf(" location %s { %s }\n", named, response)
	// gRPC paths cannot host HTML pages; HTTP token-only routes keep them so invitees can sign in to manage tokens.
	if !grpc {
		head += fmt.Sprintf(" location ^~ %s { proxy_pass http://%s%s; proxy_http_version 1.1; %s proxy_set_header X-Forwarded-Proto $scheme; proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for; }\n", prefix, route.Controller, appaccess.PathPrefix, identity)
	}
	return head, "auth_request " + check + "; error_page 401 = " + named + "; " + stripAccessCredentials(grpc), nil
}

// stripAccessCredentials keeps Hostlier tokens and invite session cookies from reaching the app after auth_request has used them.
// Other Authorization values and application cookies pass through unchanged.
// Every app location sets its own proxy headers, so adding these does not drop inherited ones.
func stripAccessCredentials(grpc bool) string {
	directive := "proxy_set_header"
	if grpc {
		directive = "grpc_set_header"
	}
	return `set $hostlier_authorization $http_authorization; if ($http_authorization ~* "^\s*bearer\s+hla_") { set $hostlier_authorization ""; } ` +
		`set $hostlier_cookie $http_cookie; ` +
		`if ($hostlier_cookie ~* "^(.*);\s*hostlier_access_[^=;\s]+=[^;]*(.*)$") { set $hostlier_cookie "$1$2"; } ` +
		`if ($hostlier_cookie ~* "^hostlier_access_[^=;\s]+=[^;]*(?:;\s*)?(.*)$") { set $hostlier_cookie "$1"; } ` +
		directive + ` Authorization $hostlier_authorization; ` + directive + ` Hostlier-Access-Token ""; ` + directive + ` Cookie $hostlier_cookie;`
}
