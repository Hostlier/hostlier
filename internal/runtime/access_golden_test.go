package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"hostlier/internal/model"
)

// TestCaddyRoutesWithoutAccessMatchPreTokenOutput pins Caddy routes for apps without access to the
// output from before access tokens existed (testdata generated from the base commit).
func TestCaddyRoutesWithoutAccessMatchPreTokenOutput(t *testing.T) {
	grpc := model.Endpoint{Exposure: "public", Route: "https://grpc.example.com", Protocol: "grpc"}
	gp := model.Endpoint{Exposure: "public", Route: "https://grpc.example.com", Protocol: "grpc", GRPC: &model.GRPCPolicy{Services: map[string]model.GRPCServicePolicy{"engine.v1.EngineService": {Methods: map[string]model.GRPCMethodPolicy{"Connect": {}}}}}}
	hp := model.Endpoint{Exposure: "public", Route: "https://api.example.com/v1", Protocol: "http", HTTP: &model.HTTPPolicy{Routes: map[string]model.HTTPRoutePolicy{"items": {Path: "/v1/items", Protocol: "http", Methods: []string{"GET"}}}}}
	specs := []model.Project{
		{Name: "web", Route: "https://web.example.test", Port: 80},
		{Name: "web", Route: "https://web.example.test/app", Port: 80},
		{Name: "fn", Kind: model.FunctionKind, Route: "https://fn.example.com", Port: 8080},
		{Name: "engine", Version: 2, Route: grpc.Route, Endpoint: &grpc},
		{Name: "engine", Version: 2, Route: gp.Route, Endpoint: &gp},
		{Name: "api", Version: 2, Route: hp.Route, Endpoint: &hp},
	}
	r := &Runtime{options: Options{ControllerUpstream: "127.0.0.1:7463"}}
	out := []any{}
	for _, spec := range specs {
		route, err := r.inviteAccessEdgeRoute(appRecord{Spec: spec, Upstream: "127.0.0.1:9000"})
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, route)
	}
	data, _ := json.MarshalIndent(out, "", " ")
	if path := os.Getenv("HOSTLIER_WRITE_GOLDEN"); path != "" {
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(filepath.Join("testdata", "no_access_caddy_routes.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(data) {
		t.Fatalf("Caddy route without access changed:\n%s", data)
	}
}
