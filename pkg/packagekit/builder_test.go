package packagekit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"

	"hostlier/pkg/workflow"
	"testing"
)

// testConfig is deliberately strict so schema drift is observable.
type testConfig struct {
	Name string `json:"name"`
}

// TestDefinition validates typed dispatch, strict config, secret aliases and secret output mapping.
func TestDefinition(t *testing.T) {
	// Exercise each controlled fixture path without real provider mutations.
	d, err := Define(Definition[testConfig, string, string, string]{Name: "fixture", Config: Codec[testConfig]{Schema: map[string]any{"type": "object"}}, Outputs: OutputCodec[string]{Codec: Codec[string]{Schema: map[string]any{"type": "string"}}, Names: []string{"credential", "status"}, Encode: func(v string) (map[string]string, map[string]string, error) {
		return map[string]string{"status": "ready"}, map[string]string{"credential": v}, nil
		// Exercise each controlled fixture path without real provider mutations.
	}}, Plan: func(context.Context, Call[testConfig, string]) (Plan[string], error) {
		return Plan[string]{Prepared: "saved", Summary: []string{"one change"}}, nil
		// Exercise each controlled fixture path without real provider mutations.
	}, Apply: func(context.Context, Call[testConfig, string], string) (Result[string, string], error) {
		return Result[string, string]{State: "receipt", Outputs: "secret-sentinel"}, nil
	}})
	// Verify the expected preparation and approval boundary.
	if err != nil {
		t.Fatal(err)
	}
	r := workflow.Request{Version: 1, Key: "operation", Action: "plan", Step: workflow.Step{Config: map[string]any{"name": "fixture"}}}
	response, err := d.Handle(context.Background(), r)
	// Verify the expected preparation and approval boundary.
	if err != nil || response.Prepared == nil {
		t.Fatal(err)
	}
	r.Action = "apply"
	r.Prepared = response.Prepared.Payload
	response, err = d.Handle(context.Background(), r)
	// Verify the expected preparation and approval boundary.
	if err != nil {
		t.Fatal(err)
	}
	// Verify the expected preparation and approval boundary.
	if response.Result.Outputs["credential"] != "" || response.Result.PrivateOutputs["credential"] != "secret-sentinel" {
		t.Fatal("private output was published")
	}
	r.Secrets = map[string]string{"unknown": "sentinel"}
	// Verify the expected preparation and approval boundary.
	if _, err = d.Handle(context.Background(), r); err == nil {
		t.Fatal("undeclared secret accepted")
	}
	r.Secrets = nil
	r.Step.Config["unknown"] = true
	// Verify the expected preparation and approval boundary.
	if _, err = d.Handle(context.Background(), r); err == nil {
		t.Fatal("unknown config accepted")
	}
}

// TestContractNames rejects duplicate and nonbinding capability aliases.
func TestContractNames(t *testing.T) {
	// Exercise each controlled fixture path without real provider mutations.
	for _, names := range [][]string{{"same", "same"}, {"BAD=VALUE"}, {"_leading"}} {
		// Verify the expected preparation and approval boundary.
		if validNames(names) {
			t.Fatal("invalid names accepted", names)
		}
	}
	// Verify the expected preparation and approval boundary.
	if !validNames([]string{"DB_URL", "endpoint"}) {
		t.Fatal("valid aliases rejected")
	}
}

// TestDeployHookDeferredInputs binds producer declarations and the immutable project
// while accepting newly provisioned values for exactly the reviewed producer aliases.
func TestDeployHookDeferredInputs(t *testing.T) {
	req := workflow.Request{Action: "plan", Key: "original", Project: []byte(`{"image":"pinned"}`), Step: workflow.Step{Hook: workflow.ProjectDeployHook, Phase: "beforeDeploy", Inputs: map[string]string{"token": "runner.credential", "cache": "redis.url"}}, Inputs: map[string]string{"cache": "known"}}
	deferred := deferredHookInputs(req)
	original := requestIdentity(req, deferred)
	req.Action = "apply"
	req.Inputs["token"] = "newly-provisioned"
	// A newly resolved value must not invalidate approval or mutate the request.
	if requestIdentity(req, deferred) != original || req.Inputs["token"] == "" {
		t.Fatal("late input did not remain bound to its reviewed producer")
	}
	req.Inputs["cache"] = "changed-known-value"
	// A known private value cannot change after the user reviewed it.
	if requestIdentity(req, deferred) == original {
		t.Fatal("known input value was not pinned")
	}
	req.Inputs["cache"] = "known"
	req.Step.Inputs["token"] = "other.credential"
	// Substituting a producer must invalidate the prepared identity.
	if requestIdentity(req, deferred) == original {
		t.Fatal("changed producer accepted")
	}
}

// TestOutputSchemaBindings proves the same output definition drives discovery and runtime enforcement.
func TestOutputSchemaBindings(t *testing.T) {
	schema := map[string]any{"properties": map[string]any{"url": map[string]any{"type": "string"}}}
	// Encode typed output values without duplicating property names in an allowlist.
	d, err := Define(Definition[string, string, string, map[string]string]{Name: "fixture", Config: Codec[string]{Schema: map[string]any{}}, Outputs: OutputCodec[map[string]string]{Codec: Codec[map[string]string]{Schema: schema}, Encode: func(o map[string]string) (map[string]string, map[string]string, error) { return o, nil, nil }},
		// This test exercises result validation directly, without provider side effects.
		Plan: func(context.Context, Call[string, string]) (Plan[string], error) { return Plan[string]{}, nil },
		// Define requires both lifecycle methods.
		Apply: func(context.Context, Call[string, string], string) (Result[string, map[string]string], error) {
			return Result[string, map[string]string]{}, nil
		}})
	// The schema alone advertises the allowed output.
	if err != nil || len(d.Capability().Outputs) != 1 || d.Capability().Outputs[0] != "url" {
		t.Fatal(err)
	}
	_, err = d.result(Result[string, map[string]string]{State: "receipt", Outputs: map[string]string{"url": "ready"}})
	// A declared output is publishable.
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.result(Result[string, map[string]string]{State: "receipt", Outputs: map[string]string{"surprise": "no"}})
	// Undeclared results still fail before they reach a consumer.
	if err == nil {
		t.Fatal("undeclared output was accepted")
	}
}

// notStartedFixture builds a typed definition whose Apply fails cleanly before external changes.
func notStartedFixture(t *testing.T) *Definition[testConfig, string, string, string] {
	t.Helper()
	// Exercise ErrNotStarted encoding and rotated-secret inspection through the typed definition contract.
	d, err := Define(Definition[testConfig, string, string, string]{
		Name:          "fixture",
		SecretAliases: []string{"connection"},
		Config:        Codec[testConfig]{Schema: map[string]any{"type": "object"}},
		Outputs: OutputCodec[string]{
			Codec: Codec[string]{Schema: map[string]any{"type": "string"}},
			Names: []string{"status"},
			// Publish a single non-sensitive status binding.
			Encode: func(v string) (map[string]string, map[string]string, error) { return map[string]string{"status": v}, nil, nil },
		},
		// Plan prepares an opaque payload bound to the initial secret.
		Plan: func(context.Context, Call[testConfig, string]) (Plan[string], error) {
			return Plan[string]{Prepared: "saved", Summary: []string{"one change"}}, nil
		},
		// Apply fails cleanly before external mutations with a static reason code and private cause.
		Apply: func(context.Context, Call[testConfig, string], string) (Result[string, string], error) {
			return Result[string, string]{}, workflow.NotStartedReason("fixture_precheck_failed", errors.New("private-admin-password"))
		},
		// Inspect verifies readiness only when presented with the rotated secret value.
		Inspect: func(_ context.Context, c Call[testConfig, string], _ string) (Observation[string, string], error) {
			// Return uncertain for the stale secret and not-started for the rotated secret.
			if c.Request.Secrets["connection"] != "rotated-secret" {
				return Observation[string, string]{Status: workflow.Uncertain}, nil
			}
			return Observation[string, string]{Status: workflow.NotStarted}, nil
		},
	})
	// Valid typed definitions must compile before serving requests.
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// TestServeApplyNotStarted verifies clean pre-mutation apply failures emit a sanitized NotStarted marker.
func TestServeApplyNotStarted(t *testing.T) {
	d := notStartedFixture(t)
	planReq := workflow.Request{Version: 1, Key: "op", Action: "plan", Step: workflow.Step{Config: map[string]any{"name": "db"}, Secrets: map[string]string{"connection": "db-admin"}}, Secrets: map[string]string{"connection": "stale-secret"}}
	planned, err := d.Handle(context.Background(), planReq)
	// Planning must succeed and return a sealed preparation envelope.
	if err != nil || planned.Prepared == nil {
		t.Fatal(err)
	}
	applyReq := planReq
	applyReq.Action = "apply"
	applyReq.Prepared = planned.Prepared.Payload
	rawReq, _ := json.Marshal(applyReq)
	var out bytes.Buffer
	// Serve must convert ErrNotStarted on apply into a bounded NotStarted wire marker without diagnostics.
	if err = Serve(context.Background(), d, bytes.NewReader(rawReq), &out); err != nil {
		t.Fatal(err)
	}
	// Private diagnostics must never cross the protocol boundary.
	if strings.Contains(out.String(), "private-admin-password") {
		t.Fatal("leaked private diagnostic", out.String())
	}
	var resp workflow.Response
	// The wire output must decode to a valid NotStarted inspection with its static reason code.
	if json.Unmarshal(out.Bytes(), &resp) != nil || resp.Inspection == nil || resp.Inspection.Status != workflow.NotStarted || resp.Inspection.Reason != "fixture_precheck_failed" || resp.Result != nil {
		t.Fatalf("unexpected apply not-started response: %s", out.String())
	}
}

// TestValidApplyResponseRejectsInvalidInspection blocks uncertain markers and arbitrary reason strings on apply.
func TestValidApplyResponseRejectsInvalidInspection(t *testing.T) {
	// Uncertain inspections cannot be returned from apply.
	if validApplyResponse(workflow.Response{Version: 1, Inspection: &workflow.Inspection{Status: workflow.Uncertain}}) {
		t.Fatal("apply accepted uncertain inspection")
	}
	// Arbitrary reason text containing URLs or punctuation must be rejected.
	if validApplyResponse(workflow.Response{Version: 1, Inspection: &workflow.Inspection{Status: workflow.NotStarted, Reason: "postgres://user:pass@host"}}) {
		t.Fatal("apply accepted non-code reason string")
	}
}

// TestRotatedSecretInspect pins apply to exact secrets while allowing read-only inspection with rotated secrets.
func TestRotatedSecretInspect(t *testing.T) {
	d := notStartedFixture(t)
	req := workflow.Request{Version: 1, Key: "op", Action: "plan", Step: workflow.Step{Config: map[string]any{"name": "db"}, Secrets: map[string]string{"connection": "db-admin"}}, Secrets: map[string]string{"connection": "stale-secret"}}
	planned, err := d.Handle(context.Background(), req)
	// Planning must succeed before testing apply and inspect identity binding.
	if err != nil || planned.Prepared == nil {
		t.Fatal(err)
	}
	req.Prepared = planned.Prepared.Payload
	req.Action = "apply"
	// Definition.Handle must preserve ErrNotStarted when secrets match the approved plan.
	if _, err = d.Handle(context.Background(), req); !errors.Is(err, workflow.ErrNotStarted) {
		t.Fatalf("expected ErrNotStarted, got %v", err)
	}
	req.Secrets = map[string]string{"connection": "rotated-secret"}
	// Apply must reject rotated secrets that were not reviewed during planning.
	if _, err = d.Handle(context.Background(), req); err == nil {
		t.Fatal("apply accepted rotated secret")
	}
	req.Action = "inspect"
	observed, err := d.Handle(context.Background(), req)
	// Read-only inspect may proceed with rotated secrets when step configuration stays identical.
	if err != nil || observed.Inspection == nil || observed.Inspection.Status != workflow.NotStarted {
		t.Fatalf("rotated-secret inspect failed: %+v %v", observed, err)
	}
	req.Step.Config = map[string]any{"name": "other"}
	// Read-only inspect must still reject changed step configuration.
	if _, err = d.Handle(context.Background(), req); err == nil {
		t.Fatal("inspect accepted changed step config")
	}
}
