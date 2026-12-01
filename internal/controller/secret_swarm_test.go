package controller

import (
	"testing"

	"hostlier/internal/model"
)

func TestSwarmScopedSecretsAccessAndIsolation(t *testing.T) {
	c := newTestController(t, t.TempDir(), &cronTestRuntime{}, nil)
	defer closeController(t, c)

	request := func(method, path string, body any, want int) map[string]any {
		t.Helper()
		status, result := call(t, c, true, method, path, body, "")
		if status != want {
			t.Fatalf("%s %s returned %d, want %d: %v", method, path, status, want, result)
		}
		return result
	}

	// Create two named swarms.
	request("POST", "/v1/swarms", map[string]any{"name": "billing"}, 200)
	request("POST", "/v1/swarms", map[string]any{"name": "analytics"}, 200)

	// Upload a secret scoped to the billing swarm.
	uploaded := request("PUT", "/v1/secrets/billing-api-key", map[string]any{
		"value": "sk_live_secret", "requestId": "req-1", "swarm": "billing",
	}, 200)
	if uploaded["swarm"] != "billing" || uploaded["revision"] == "" {
		t.Fatalf("unexpected upload reply: %+v", uploaded)
	}

	// Reject combining owner and swarm, or changing swarm scope on an existing secret.
	request("PUT", "/v1/secrets/bad-scope", map[string]any{
		"value": "x", "requestId": "req-bad", "owner": "app", "swarm": "billing",
	}, 400)
	request("PUT", "/v1/secrets/billing-api-key", map[string]any{
		"value": "sk_live_new", "requestId": "req-2", "swarm": "analytics",
	}, 400)

	// Listing with ?swarm=billing returns only billing secrets with swarm metadata.
	listed := request("GET", "/v1/secrets?swarm=billing", nil, 200)["secrets"].([]any)
	if len(listed) != 1 || listed[0].(map[string]any)["name"] != "billing-api-key" || listed[0].(map[string]any)["swarm"] != "billing" {
		t.Fatalf("unexpected filtered secret list: %+v", listed)
	}
	emptyList := request("GET", "/v1/secrets?swarm=analytics", nil, 200)["secrets"].([]any)
	if len(emptyList) != 0 {
		t.Fatalf("expected no secrets in analytics swarm, got %+v", emptyList)
	}

	// An app in the billing swarm can plan using the billing swarm secret.
	billingApp := project()
	billingApp.Name = "invoicer"
	billingApp.Swarm = "billing"
	billingApp.Secrets = map[string]string{"API_KEY": "billing-api-key"}
	request("POST", "/v1/plans", map[string]any{"spec": billingApp}, 200)

	// An app in another swarm (or default swarm) is blocked from referencing billing's secret.
	otherApp := project()
	otherApp.Name = "reporter"
	otherApp.Swarm = "analytics"
	otherApp.Secrets = map[string]string{"API_KEY": "billing-api-key"}
	denied := request("POST", "/v1/plans", map[string]any{"spec": otherApp}, 400)
	if code(denied) != "SECRET_SWARM" {
		t.Fatalf("expected SECRET_SWARM, got %+v", denied)
	}

	// Deleting a swarm that still owns secrets must fail until its secrets are deleted.
	delBusy := request("DELETE", "/v1/swarms/billing", nil, 409)
	if code(delBusy) != "SWARM_NOT_EMPTY" {
		t.Fatalf("expected SWARM_NOT_EMPTY, got %+v", delBusy)
	}
	request("DELETE", "/v1/secrets/billing-api-key", nil, 200)
	request("DELETE", "/v1/swarms/billing", nil, 200)

	// Verify standalone cron in a swarm can also access swarm-scoped secrets.
	request("PUT", "/v1/secrets/analytics-token", map[string]any{
		"value": "tok_123", "requestId": "req-3", "swarm": "analytics",
	}, 200)
	cronSpec := model.Project{
		Version:  2,
		Kind:     model.CronKind,
		Name:     "analytics-ping",
		Swarm:    "analytics",
		Schedule: "@hourly",
		HTTP:     &model.CronHTTP{Method: "GET", URL: "https://api.example.com/ping", Headers: map[string]string{"Authorization": "Bearer ${TOKEN}"}},
		Secrets:  map[string]string{"TOKEN": "analytics-token"},
	}
	request("POST", "/v1/plans", map[string]any{"spec": cronSpec}, 200)
}
