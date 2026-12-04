package runtime

import (
	"encoding/json"
	"strings"
	"testing"

	"hostlier/internal/model"
)

func accessEdge(t *testing.T, spec model.Project) (map[string]any, string) {
	t.Helper()
	r := &Runtime{options: Options{ControllerUpstream: "127.0.0.1:7463"}}
	route, err := r.inviteAccessEdgeRoute(appRecord{Spec: spec, Upstream: "127.0.0.1:9000"})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(route)
	return route, string(data)
}

func grpcPolicySpec(access *model.AccessPolicy) model.Project {
	e := model.Endpoint{Exposure: "public", Route: "https://grpc.example.com", Protocol: "grpc", GRPC: &model.GRPCPolicy{Services: map[string]model.GRPCServicePolicy{"engine.v1.EngineService": {Methods: map[string]model.GRPCMethodPolicy{"Connect": {}}}}}}
	return model.Project{Name: "engine", Version: 2, Route: e.Route, Endpoint: &e, Access: access}
}

func httpPolicySpec(access *model.AccessPolicy) model.Project {
	e := model.Endpoint{Exposure: "public", Route: "https://api.example.com/v1", Protocol: "http", HTTP: &model.HTTPPolicy{Routes: map[string]model.HTTPRoutePolicy{"items": {Path: "/v1/items", Protocol: "http", Methods: []string{"GET"}}}}}
	return model.Project{Name: "api", Version: 2, Route: e.Route, Endpoint: &e, Access: access}
}

func TestCaddyGRPCPolicyAccessGuardsAllowedRulesOnly(t *testing.T) {
	route, text := accessEdge(t, grpcPolicySpec(&model.AccessPolicy{Mode: "invite"}))
	rules := route["handle"].([]any)[0].(map[string]any)["routes"].([]any)
	if len(rules) != 2 {
		t.Fatalf("gRPC must not add sign-in pages: %s", text)
	}
	allowed := rules[0].(map[string]any)["handle"].([]any)
	if allowed[0].(map[string]any)["rewrite"] == nil {
		t.Fatalf("allowed rule not checked first: %s", text)
	}
	deny := rules[1].(map[string]any)["handle"].([]any)
	if len(deny) != 1 || deny[0].(map[string]any)["status_code"] != 200 {
		t.Fatalf("deny rule changed: %s", text)
	}
	if !strings.Contains(text, `"Grpc-Status":["16"]`) || strings.Contains(text, `"status_code":302`) {
		t.Fatalf("expected UNAUTHENTICATED, got %s", text)
	}
}

func TestCaddyHTTPPolicyTokenAccessReturns401(t *testing.T) {
	route, text := accessEdge(t, httpPolicySpec(&model.AccessPolicy{Mode: "invite"}))
	rules := route["handle"].([]any)[0].(map[string]any)["routes"].([]any)
	if len(rules) != 3 || !strings.Contains(text, `"path":["/v1/.hostlier/access/*"]`) {
		t.Fatalf("expected pages, allowed, deny: %s", text)
	}
	if !strings.Contains(text, `"status_code":401`) || !strings.Contains(text, `"status_code":403`) || strings.Contains(text, `"status_code":302`) {
		t.Fatalf("token-only policy must answer 401 and keep 403 denial: %s", text)
	}
}

func TestCaddyGRPCEndpointAccess(t *testing.T) {
	e := model.Endpoint{Exposure: "public", Route: "https://grpc.example.com", Protocol: "grpc"}
	_, text := accessEdge(t, model.Project{Name: "engine", Version: 2, Route: e.Route, Endpoint: &e, Access: &model.AccessPolicy{Mode: "invite"}})
	if !strings.Contains(text, `"Grpc-Status":["16"]`) || strings.Contains(text, "/.hostlier/access/*") {
		t.Fatalf("gRPC endpoint: %s", text)
	}
}

func TestCaddyFunctionAccessDefaultsToToken(t *testing.T) {
	_, text := accessEdge(t, model.Project{Name: "fn", Kind: model.FunctionKind, Route: "https://fn.example.com", Port: 8080, Access: &model.AccessPolicy{Mode: "invite"}})
	if !strings.Contains(text, `"status_code":401`) || strings.Contains(text, `"status_code":302`) {
		t.Fatalf("function: %s", text)
	}
}

func TestCaddyPolicyRoutesWithoutAccessUnchanged(t *testing.T) {
	for _, spec := range []model.Project{grpcPolicySpec(nil), httpPolicySpec(nil)} {
		before, _ := applicationEdgeRoute(appRecord{Spec: spec, Upstream: "127.0.0.1:9000"})
		_, after := accessEdge(t, spec)
		x, _ := json.Marshal(before)
		if string(x) != after {
			t.Fatalf("changed:\n%s\n%s", x, after)
		}
	}
}

func TestCaddyScaledToZeroPolicyAccessStillGuarded(t *testing.T) {
	spec := grpcPolicySpec(&model.AccessPolicy{Mode: "invite"})
	zero := 0
	spec.Replicas = &zero
	_, text := accessEdge(t, spec)
	if !strings.Contains(text, `"uri":"/.hostlier/access/check"`) {
		t.Fatalf("scaled-to-zero route lost its guard: %s", text)
	}
}
