package nginx

import (
	"strings"
	"testing"

	"hostlier/internal/model"
)

var inviteToken = &model.AccessPolicy{Mode: "invite"}

func grpcPolicyEndpoint() model.Endpoint {
	return model.Endpoint{Exposure: "public", Route: "https://grpc.example.com", Protocol: "grpc", GRPC: &model.GRPCPolicy{Services: map[string]model.GRPCServicePolicy{"engine.v1.EngineService": {Methods: map[string]model.GRPCMethodPolicy{"Connect": {}}}}}}
}

func httpPolicyEndpoint() model.Endpoint {
	return model.Endpoint{Exposure: "public", Route: "https://api.example.com/v1", Protocol: "http", HTTP: &model.HTTPPolicy{Routes: map[string]model.HTTPRoutePolicy{"items": {Path: "/v1/items", Protocol: "http", Methods: []string{"GET"}}}}}
}

func renderAccess(t *testing.T, p model.Project) string {
	t.Helper()
	text, err := renderRoute(Route{Project: p, Upstreams: []string{"127.0.0.1:50051"}, Controller: "127.0.0.1:7463"})
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func TestNginxGRPCEndpointAccessReturnsUnauthenticated(t *testing.T) {
	e := model.Endpoint{Exposure: "public", Route: "https://grpc.example.com", Protocol: "grpc"}
	text := renderAccess(t, model.Project{Name: "engine", Route: e.Route, Endpoint: &e, Access: inviteToken})
	for _, want := range []string{
		"location @hostlier_access_engine { " + grpcUnauthenticated + " }",
		"location ^~ / { auth_request /.hostlier-access-check/engine; error_page 401 = @hostlier_access_engine; " + stripAccessCredentials(true) + " grpc_pass",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
	if strings.Contains(text, "return 302") || strings.Contains(text, "/.hostlier/access/ {") {
		t.Fatalf("gRPC route must not redirect or serve sign-in pages:\n%s", text)
	}
}

func TestNginxGRPCPolicyGuardsOnlyAllowedMethods(t *testing.T) {
	e := grpcPolicyEndpoint()
	text := renderAccess(t, model.Project{Name: "engine", Route: e.Route, Endpoint: &e, Access: inviteToken})
	if !strings.Contains(text, "location = /engine.v1.EngineService/Connect { auth_request /.hostlier-access-check/engine; error_page 401 = @hostlier_access_engine; "+stripAccessCredentials(true)+" if ($request_method != POST)") {
		t.Fatalf("allowed method not guarded:\n%s", text)
	}
	if !strings.Contains(text, "location ^~ / { default_type application/grpc; add_header grpc-status 7 always;") {
		t.Fatalf("deny location changed:\n%s", text)
	}
	if !strings.Contains(text, "grpc-status 16") {
		t.Fatal("missing UNAUTHENTICATED mapping")
	}
}

func TestNginxHTTPPolicyTokenAccessReturns401JSON(t *testing.T) {
	e := httpPolicyEndpoint()
	text := renderAccess(t, model.Project{Name: "api", Route: e.Route, Endpoint: &e, Access: inviteToken})
	if !strings.Contains(text, "location = /v1/items { auth_request /.hostlier-access-check/api_") || !strings.Contains(text, tokenUnauthenticated) {
		t.Fatalf("allowed route not guarded with 401 JSON:\n%s", text)
	}
	if !strings.Contains(text, "location ^~ /v1/ { return 403; }") || strings.Contains(text, "return 302") {
		t.Fatalf("deny or redirect wrong:\n%s", text)
	}
	if !strings.Contains(text, "location ^~ /v1/.hostlier/access/ {") {
		t.Fatalf("token-only HTTP route needs sign-in pages for self-service tokens:\n%s", text)
	}
}

func TestNginxFunctionAccessIsTokenOnly(t *testing.T) {
	text := renderAccess(t, model.Project{Name: "fn", Kind: model.FunctionKind, Route: "fn.example.com", Access: inviteToken})
	if !strings.Contains(text, tokenUnauthenticated) || strings.Contains(text, "return 302") {
		t.Fatalf("function access must answer 401:\n%s", text)
	}
	browser := renderAccess(t, model.Project{Name: "fn", Kind: model.FunctionKind, Route: "fn.example.com", Access: &model.AccessPolicy{Mode: "invite", Clients: []string{"browser", "token"}}})
	if !strings.Contains(browser, "return 302 /.hostlier/access/?next=$request_uri;") {
		t.Fatalf("explicit browser clients must redirect:\n%s", browser)
	}
}

func TestNginxPolicyAndGRPCWithoutAccessUnchanged(t *testing.T) {
	for _, e := range []model.Endpoint{grpcPolicyEndpoint(), httpPolicyEndpoint(), {Exposure: "public", Route: "https://grpc.example.com", Protocol: "grpc"}} {
		e := e
		a := renderAccess(t, model.Project{Name: "x", Route: e.Route, Endpoint: &e})
		b := renderAccess(t, model.Project{Name: "x", Route: e.Route, Endpoint: &e, Access: nil})
		if a != b || strings.Contains(a, "auth_request") || strings.Contains(a, "hostlier-access") {
			t.Fatalf("render without access changed:\n%s", a)
		}
	}
}
