package nginx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hostlier/internal/model"
)

// TestRoutesWithoutAccessMatchPreTokenOutput pins edge output for apps without access to the
// rendering from before access tokens existed (testdata generated from the base commit).
func TestRoutesWithoutAccessMatchPreTokenOutput(t *testing.T) {
	grpc := model.Endpoint{Exposure: "public", Route: "https://grpc.example.com", Protocol: "grpc"}
	gp := model.Endpoint{Exposure: "public", Route: "https://grpc.example.com", Protocol: "grpc", GRPC: &model.GRPCPolicy{Services: map[string]model.GRPCServicePolicy{"engine.v1.EngineService": {Methods: map[string]model.GRPCMethodPolicy{"Connect": {}}}}}}
	hp := model.Endpoint{Exposure: "public", Route: "https://api.example.com/v1", Protocol: "http", HTTP: &model.HTTPPolicy{Routes: map[string]model.HTTPRoutePolicy{"items": {Path: "/v1/items", Protocol: "http", Methods: []string{"GET"}}}}}
	projects := []model.Project{
		{Name: "web", Route: "web.example"},
		{Name: "web", Route: "web.example/app"},
		{Name: "fn", Kind: model.FunctionKind, Route: "fn.example.com"},
		{Name: "engine", Route: grpc.Route, Endpoint: &grpc},
		{Name: "engine", Route: gp.Route, Endpoint: &gp},
		{Name: "api", Route: hp.Route, Endpoint: &hp},
	}
	var out strings.Builder
	for _, p := range projects {
		text, err := renderRoute(Route{Project: p, Upstreams: []string{"127.0.0.1:9000"}, Controller: "127.0.0.1:7463"})
		if err != nil {
			t.Fatal(err)
		}
		out.WriteString(text + "----\n")
	}
	golden := filepath.Join("testdata", "no_access_routes.golden")
	if path := os.Getenv("HOSTLIER_WRITE_GOLDEN"); path != "" {
		if err := os.WriteFile(path, []byte(out.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != out.String() {
		t.Fatalf("render without access changed:\n%s", out.String())
	}
}
