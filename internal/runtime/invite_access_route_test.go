package runtime

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"hostlier/internal/model"
)

func TestPublicAppEdgeRouteUnchangedByInviteAccess(t *testing.T) {
	r := &Runtime{options: Options{ControllerUpstream: "127.0.0.1:7463"}}
	for _, route := range []string{"https://web.example.test", "https://web.example.test/app"} {
		a := appRecord{Spec: model.Project{Name: "web", Route: route, Port: 80}, Upstream: "127.0.0.1:9000"}
		before, _ := applicationEdgeRoute(a)
		after, err := r.inviteAccessEdgeRoute(a)
		if err != nil {
			t.Fatal(err)
		}
		x, _ := json.Marshal(before)
		y, _ := json.Marshal(after)
		if string(x) != string(y) {
			t.Fatalf("public route changed:\n%s\n%s", x, y)
		}
	}
}

func TestInviteOnlyCaddyRouteChecksControllerFirst(t *testing.T) {
	r := &Runtime{options: Options{ControllerUpstream: "127.0.0.1:7463"}}
	a := appRecord{Spec: model.Project{Name: "web", Route: "https://web.example.test/app", Port: 80, Access: &model.AccessPolicy{Mode: "invite"}}, Upstream: "127.0.0.1:9000"}
	route, err := r.inviteAccessEdgeRoute(a)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(route)
	text := string(data)
	for _, want := range []string{
		`"@id":"hostlier-app-web"`,
		`"path":["/app/.hostlier/access/*"]`,
		`"strip_path_prefix":"/app"`,
		`"uri":"/.hostlier/access/check"`,
		`"X-Hostlier-App":["web"]`,
		`"X-Hostlier-Access-Base":["/app"]`,
		`"Location":["/app/.hostlier/access/?next={http.request.uri}"]`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %s in %s", want, text)
		}
	}
	inner := route["handle"].([]any)[0].(map[string]any)["routes"].([]any)
	guarded := inner[1].(map[string]any)["handle"].([]any)
	first := guarded[0].(map[string]any)
	if first["handler"] != "reverse_proxy" || first["rewrite"] == nil {
		t.Fatalf("check must run before the app: %v", first)
	}
	if strings.Index(text, `"dial":"127.0.0.1:7463"`) > strings.Index(text, `"dial":"127.0.0.1:9000"`) {
		t.Fatal("app proxied before access check")
	}
}

func TestCaddyStripsAccessTokensAfterTheCheck(t *testing.T) {
	strip := stripAccessCredentials()
	routes := strip["routes"].([]any)
	always := routes[0].(map[string]any)["handle"].([]any)[0].(map[string]any)
	if always["request"].(map[string]any)["delete"].([]string)[0] != "Hostlier-Access-Token" {
		t.Fatal("Hostlier-Access-Token not deleted")
	}
	conditional := routes[1].(map[string]any)
	pattern := conditional["match"].([]any)[0].(map[string]any)["header_regexp"].(map[string]any)["Authorization"].(map[string]any)["pattern"].(string)
	re := regexp.MustCompile(pattern)
	if !re.MatchString("Bearer hla_abc") || !re.MatchString("bearer  hla_abc") || re.MatchString("Bearer fn-secret") || re.MatchString("Basic aGxhXw==") {
		t.Fatalf("pattern %q strips the wrong Authorization values", pattern)
	}
}
