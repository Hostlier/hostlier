package localui

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAppAccessActionsBecomeApprovals(t *testing.T) {
	remote := &workloadRemote{}
	s := newWorkloadTestServer(t, remote)
	cases := []struct{ path, body, method, target string }{
		{"/api/app-access/web/invites", `{"email":"A@x.com","tokens":true}`, "POST", "/v1/app-access/web/invites"},
		{"/api/app-access/web/invites/a@x.com/revoke", `{}`, "DELETE", "/v1/app-access/web/invites/a@x.com"},
		{"/api/app-access/web/invites/a@x.com/tokens", `{"allowed":true}`, "PUT", "/v1/app-access/web/invites/a@x.com/tokens"},
		{"/api/app-access/web/invites/a@x.com/tokens", `{"allowed":false}`, "DELETE", "/v1/app-access/web/invites/a@x.com/tokens"},
		{"/api/app-access/web/tokens", `{"email":"a@x.com","name":"ci","ttl":"never"}`, "POST", "/v1/app-access/web/tokens"},
		{"/api/app-access/web/tokens/tok_abc/revoke", `{}`, "DELETE", "/v1/app-access/web/tokens/tok_abc"},
	}
	for _, c := range cases {
		w := uiCall(s, "POST", c.path, c.body, s.token, s.origin)
		if w.Code != http.StatusOK || remote.intent["method"] != c.method || remote.intent["path"] != c.target {
			t.Fatalf("%s: %d %s %#v", c.path, w.Code, w.Body.String(), remote.intent)
		}
	}
	for _, bad := range []struct{ path, body string }{
		{"/api/app-access/web/invites", `{"email":"nope"}`},
		{"/api/app-access/web/tokens", `{"email":"a@x.com","extra":1}`},
		{"/api/app-access/web/tokens/../revoke", `{}`},
		{"/api/app-access/web/tokens/abc/revoke", `{}`},
	} {
		remote.intent = nil
		if w := uiCall(s, "POST", bad.path, bad.body, s.token, s.origin); w.Code == http.StatusOK || remote.intent != nil {
			t.Fatalf("%s accepted: %d", bad.path, w.Code)
		}
	}
}

func TestAppAccessReadRoutes(t *testing.T) {
	for path, want := range map[string]string{
		"/api/app-access":             "/v1/app-access",
		"/api/app-access/web/invites": "/v1/app-access/web/invites",
		"/api/app-access/web/tokens":  "/v1/app-access/web/tokens",
	} {
		got, err := pageReadRoute(httptest.NewRequest("GET", path, nil))
		if err != nil || got != want {
			t.Errorf("%s: %q %v", path, got, err)
		}
	}
	if _, err := pageReadRoute(httptest.NewRequest("GET", "/api/app-access/web/secrets", nil)); err == nil {
		t.Fatal("unknown app-access read accepted")
	}
}
