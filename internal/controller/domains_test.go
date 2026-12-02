package controller

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestAddMultipleDomainsAtomically(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
	defer closeController(t, c)

	// Add multiple domains in one request (including uppercase + duplicate).
	status, out := call(t, c, true, "POST", "/v1/domains", map[string]any{
		"domains": []string{"alpha.test", "BETA.TEST", "alpha.test", "gamma.test"},
	}, "")
	if status != 200 {
		t.Fatalf("multi-domain add failed (%d): %+v", status, out)
	}
	raw, _ := json.Marshal(out)
	for _, want := range []string{"example.com", "alpha.test", "beta.test", "gamma.test"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("missing domain %q in %s", want, string(raw))
		}
	}

	// Atomicity: one invalid domain in a batch must reject the entire batch without partial mutation.
	status, _ = call(t, c, true, "POST", "/v1/domains", map[string]any{
		"domains": []string{"valid-unused.test", "not a valid domain!"},
	}, "")
	if status == 200 {
		t.Fatal("invalid domain in batch should be rejected")
	}
	_, cur := call(t, c, true, "GET", "/v1/domains", nil, "")
	curRaw, _ := json.Marshal(cur)
	if strings.Contains(string(curRaw), "valid-unused.test") {
		t.Fatalf("failed batch partially persisted domain: %s", string(curRaw))
	}

	// Conflicting single + multi fields must fail.
	status, _ = call(t, c, true, "POST", "/v1/domains", map[string]any{
		"domain":  "a.test",
		"domains": []string{"b.test"},
	}, "")
	if status == 200 {
		t.Fatal("providing both domain and domains must fail")
	}

	// Human approval review must visibly expose "domains".
	body, _ := json.Marshal(map[string]any{"domains": []string{"one.test", "two.test"}})
	review, err := c.humanReview(humanRequest{Method: "POST", Path: "/v1/domains", Body: body}, "local")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(review), `"domains"`) || !strings.Contains(string(review), `"two.test"`) {
		t.Fatalf("humanReview must expose domains list: %s", string(review))
	}
}

func TestMissingReferencedSecretsAreNamedInError(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
	defer closeController(t, c)

	specSingle := project()
	specSingle.Secrets = map[string]string{"API_TOKEN": "stripe_api_key"}
	if _, err := c.references(specSingle, nil); err == nil || !strings.Contains(err.Error(), "stripe_api_key") {
		t.Fatalf("expected missing secret name stripe_api_key in error, got %v", err)
	}

	specMulti := project()
	specMulti.Secrets = map[string]string{
		"API_TOKEN": "stripe_api_key",
		"DB_PASS":   "db_password",
	}
	if _, err := c.references(specMulti, nil); err == nil || !strings.Contains(err.Error(), "db_password, stripe_api_key") {
		t.Fatalf("expected sorted missing secret names in error, got %v", err)
	}
}

// TestRemoveDomainAcceptsNullBodyAndRejectsUnexpectedFields verifies bodyless DELETE through approval wrappers.
func TestRemoveDomainAcceptsNullBodyAndRejectsUnexpectedFields(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
	defer closeController(t, c)

	// Add two removable domains so we can test empty/null bodies and still reject unexpected fields.
	if status, out := call(t, c, true, "POST", "/v1/domains", map[string]any{"domains": []string{"unused-a.test", "unused-b.test"}}, ""); status != 200 {
		t.Fatalf("add domains failed (%d): %+v", status, out)
	}
	// Unexpected payload fields on DELETE must remain rejected.
	if status, _ := call(t, c, true, "DELETE", "/v1/domains/unused-a.test", map[string]any{"unexpected": true}, ""); status == 200 {
		t.Fatal("DELETE domain with unexpected fields should be rejected")
	}
	// JSON null payload (as serialized by older approval wrappers) must succeed.
	if status, out := call(t, c, true, "DELETE", "/v1/domains/unused-a.test", nil, ""); status != 200 {
		t.Fatalf("DELETE domain with nil/null body failed (%d): %+v", status, out)
	}
	// Empty object payload must also succeed.
	if status, out := call(t, c, true, "DELETE", "/v1/domains/unused-b.test", map[string]any{}, ""); status != 200 {
		t.Fatalf("DELETE domain with empty object failed (%d): %+v", status, out)
	}
}
