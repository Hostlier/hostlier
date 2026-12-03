package nginx

import (
	"strings"
	"testing"

	"hostlier/internal/model"
)

func inviteRender(t *testing.T, access *model.AccessPolicy, route string, gateway bool) (string, error) {
	t.Helper()
	o := defaults(Options{Directory: "/var/lib/hostlier-invite-test", Gateway: gateway})
	routes := []Route{{Project: model.Project{Name: "web", Route: route, Access: access}, Upstreams: []string{"127.0.0.1:8080"}}}
	data, err := Render(o, "control.example", "127.0.0.1:7463", routes)
	return string(data), err
}

func TestPublicNginxRouteHasNoAccessDirectives(t *testing.T) {
	for _, route := range []string{"web.example", "web.example/app"} {
		absent, err := inviteRender(t, nil, route, false)
		if err != nil {
			t.Fatal(err)
		}
		explicit, _ := inviteRender(t, &model.AccessPolicy{Mode: "public"}, route, false)
		if absent != explicit || strings.Contains(absent, "auth_request") || strings.Contains(absent, "/.hostlier") {
			t.Fatalf("public render changed:\n%s", absent)
		}
	}
}

func TestInviteOnlyNginxRouteUsesAuthRequest(t *testing.T) {
	text, err := inviteRender(t, &model.AccessPolicy{Mode: "invite"}, "web.example/app", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"location = /.hostlier-access-check/web { internal; proxy_pass http://127.0.0.1:7463/.hostlier/access/check; proxy_pass_request_body off;",
		"proxy_set_header X-Hostlier-App web; proxy_set_header X-Hostlier-Access-Base /app;",
		"location @hostlier_access_web { return 302 /app/.hostlier/access/?next=$request_uri; }",
		"location ^~ /app/.hostlier/access/ { proxy_pass http://127.0.0.1:7463/.hostlier/access/;",
		"location ^~ /app/ { auth_request /.hostlier-access-check/web; error_page 401 = @hostlier_access_web; proxy_pass http://hostlier_up_",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
	if _, err := inviteRender(t, &model.AccessPolicy{Mode: "invite"}, "web.example", true); err == nil {
		t.Fatal("gateway must refuse invite-only routes rather than publish them")
	}
}
