package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestServerDomainsAddSupportsSingleAndMultipleDomains(t *testing.T) {
	runAdd := func(args ...string) call {
		t.Helper()
		f := &fakeClient{reply: func(c call) (any, error) {
			return map[string]any{"domains": []string{"example.com"}}, nil
		}}
		if _, err := invoke(args, "", Options{Client: f}); err != nil {
			t.Fatalf("%v failed: %v", args, err)
		}
		if len(f.calls) != 1 {
			t.Fatalf("%v expected 1 controller call, got %d", args, len(f.calls))
		}
		return f.calls[0]
	}

	// Single domain stays backwards-compatible with {"domain": "..."}.
	c1 := runAdd("server", "domains", "add", "solo.example.com")
	raw1, _ := json.Marshal(c1.body)
	if c1.method != "POST" || c1.path != "/v1/domains" || !strings.Contains(string(raw1), `"domain":"solo.example.com"`) {
		t.Fatalf("unexpected single domain payload: %+v %s", c1, string(raw1))
	}

	// Space-separated multiple domains send one atomic {"domains": [...]} request.
	c2 := runAdd("server", "domains", "add", "one.example.com", "two.example.com", "three.example.com")
	raw2, _ := json.Marshal(c2.body)
	if c2.method != "POST" || c2.path != "/v1/domains" || string(raw2) != `{"domains":["one.example.com","two.example.com","three.example.com"]}` {
		t.Fatalf("unexpected space-separated payload: %+v %s", c2, string(raw2))
	}

	// Comma-separated and mixed domains deduplicate and send one atomic request.
	c3 := runAdd("domains", "add", "a.example.com,b.example.com", "B.EXAMPLE.COM", "c.example.com")
	raw3, _ := json.Marshal(c3.body)
	if string(raw3) != `{"domains":["a.example.com","b.example.com","c.example.com"]}` {
		t.Fatalf("unexpected mixed payload: %s", string(raw3))
	}
}

// TestDomainsRemoveOmitsNilBodyInApprovalRequest ensures bodyless DELETE does not send JSON null.
func TestDomainsRemoveOmitsNilBodyInApprovalRequest(t *testing.T) {
	var approvalReq map[string]any
	stub := &stubRequester{handler: func(method, path string, body any) (any, error) {
		switch method + " " + path {
		case "POST /v1/approvals":
			approvalReq = body.(map[string]any)
			return map[string]any{"id": "apr-1", "status": "approved"}, nil
		case "POST /v1/approvals/apr-1/execute":
			return map[string]any{"domains": []string{"example.com"}}, nil
		default:
			t.Fatalf("unexpected request: %s %s", method, path)
			return nil, nil
		}
	}}
	if _, err := invoke([]string{"domains", "remove", "extra.example.com"}, "", Options{Client: stub}); err != nil {
		t.Fatalf("domains remove failed: %v", err)
	}
	if _, hasBody := approvalReq["body"]; hasBody {
		t.Fatalf("bodyless DELETE approval should omit body key, got %+v", approvalReq)
	}
}
