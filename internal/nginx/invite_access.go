package nginx

import (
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

// inviteAccessLocations guards an invite-only app's locations with auth_request against the controller.
// A failing or unreachable controller yields 500 from auth_request, so the edge fails closed.
func inviteAccessLocations(route Route, base, rendered string) (string, error) {
	if !model.InviteOnly(route.Project) {
		return rendered, nil
	}
	app := route.Project.Name
	if !safeAppName.MatchString(app) || !safeBase.MatchString(base) {
		return "", fmt.Errorf("invalid invite-only route")
	}
	if err := validUpstream(route.Controller); err != nil {
		return "", err
	}
	check := "/.hostlier-access-check/" + app
	named := "@hostlier_access_" + app
	prefix := strings.TrimSuffix(base, "/") + appaccess.PathPrefix
	identity := fmt.Sprintf("proxy_set_header Host $host; proxy_set_header %s %s; proxy_set_header %s %s;", appaccess.AppHeader, app, appaccess.BaseHeader, base)
	guarded := locationOpen.ReplaceAllString(rendered, "$1 auth_request "+check+"; error_page 401 = "+named+";")
	return fmt.Sprintf(" location = %s { internal; proxy_pass http://%s%s; proxy_pass_request_body off; proxy_set_header Content-Length \"\"; %s }\n", check, route.Controller, appaccess.CheckPath, identity) +
		fmt.Sprintf(" location %s { return 302 %s?next=$request_uri; }\n", named, prefix) +
		fmt.Sprintf(" location ^~ %s { proxy_pass http://%s%s; proxy_http_version 1.1; %s proxy_set_header X-Forwarded-Proto $scheme; proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for; }\n", prefix, route.Controller, appaccess.PathPrefix, identity) +
		guarded, nil
}
