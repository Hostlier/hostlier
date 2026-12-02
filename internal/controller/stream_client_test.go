package controller

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"hostlier/internal/client"
)

// The CLI client is gRPC-only; operation stream resumption across a dropped connection is
// covered end to end by TestGRPCOperationSurvivesLostConnection using these shared helpers.

// acceptStreamDeployment submits an approved deployment with a secret that must never enter stream output.
func acceptStreamDeployment(t *testing.T, remote *client.Client, ctx context.Context, f *humanFixture) string {
	t.Helper()
	a := f.propose(t, "PUT", "/v1/secrets/key", map[string]any{"value": "stream-private-credential", "requestId": "stream-secret"})
	status, result := approveFixtureRequest(t, f, a)
	// Stop when fixture setup or the exercised operation fails.
	if status != 200 {
		t.Fatal(status, result)
	}
	spec := project()
	spec.Secrets = map[string]string{"KEY": "key"}
	plan := streamRequest(t, remote, ctx, "POST", "/v1/plans", map[string]any{"spec": spec})
	a = f.propose(t, "POST", "/v1/plans/"+plan["id"].(string)+"/apply", map[string]any{"approved": true, "fingerprint": plan["fingerprint"], "requestId": "stream-apply"})
	status, accepted := approveFixtureRequest(t, f, a)
	// Stop when fixture setup or the exercised operation fails.
	if status != 200 {
		t.Fatal(status, accepted)
	}
	return accepted["operationId"].(string)
}

// streamRequest keeps setup failures distinct from reconnect and delivery assertions.
func streamRequest(t *testing.T, remote *client.Client, ctx context.Context, method, path string, body any) map[string]any {
	t.Helper()
	var result map[string]any
	// Require each authenticated setup request to succeed before starting observation.
	if err := remote.Request(ctx, method, path, body, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

// assertStreamDelivery checks replay uniqueness, final success and credential redaction together.
func assertStreamDelivery(t *testing.T, events []client.OperationEvent) {
	t.Helper()
	seen := map[string]bool{}
	terminal := ""
	for _, event := range events {
		// Neither log nor operation snapshots may expose resolved secret values.
		if strings.Contains(string(event.Data), "stream-private-credential") {
			t.Fatal("credential leaked in operation stream")
		}
		// Only log events carry replay identities; snapshots may legitimately repeat.
		if event.ID != "" {
			if seen[event.ID] {
				t.Fatal("duplicate replayed log")
			}
			seen[event.ID] = true
		}
		// The terminal operation snapshot is the authoritative completion signal.
		if event.Event == "operation" {
			var operation Operation
			if err := json.Unmarshal(event.Data, &operation); err != nil {
				t.Fatal(err)
			}
			terminal = operation.Status
		}
	}
	// Resumption must deliver both progress and the final durable success result.
	if len(seen) < 2 || terminal != "succeeded" {
		t.Fatalf("incomplete event stream: logs=%d status=%s", len(seen), terminal)
	}
}
