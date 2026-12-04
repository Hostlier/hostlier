package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hostlier/internal/appaccess"
	"hostlier/internal/emailauth"
	"hostlier/internal/model"
)

func tokenProject() model.Project {
	p := inviteProject()
	p.Access.Clients = []string{model.AccessClientBrowser, model.AccessClientToken}
	return p
}

func edgeToken(c *Controller, token string) int {
	r := httptest.NewRequest("GET", appaccess.CheckPath, nil)
	r.Host = "web.example.test"
	r.Header.Set(appaccess.AppHeader, "web")
	r.Header.Set(appaccess.BaseHeader, "/")
	if strings.HasPrefix(token, appaccess.TokenPrefix) {
		r.Header.Set("Authorization", "Bearer "+token)
	} else {
		r.Header.Set(appaccess.TokenHeader, token)
	}
	w := httptest.NewRecorder()
	c.Handler().ServeHTTP(w, r)
	return w.Code
}

func TestOperatorTokenLifecycle(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
	c.opts.EmailEnrollment = &emailauth.Service{Sender: &accessMail{}}
	c.initializeAppAccess()
	if err := c.recordAppAccess(tokenProject()); err != nil {
		t.Fatal(err)
	}
	if status, _ := call(t, c, true, "POST", "/v1/app-access/web/tokens", map[string]any{"email": "z@x.com"}, ""); status == 200 {
		t.Fatal("token issued for an uninvited address")
	}
	if status, _ := call(t, c, true, "POST", "/v1/app-access/web/tokens", map[string]any{"email": "a@x.com", "ttl": "400d"}, ""); status == 200 {
		t.Fatal("ttl above 365d accepted")
	}
	status, out := call(t, c, true, "POST", "/v1/app-access/web/tokens", map[string]any{"email": "a@x.com", "name": "ci", "ttl": "never"}, "")
	token, _ := out["token"].(string)
	if status != 200 || !strings.HasPrefix(token, appaccess.TokenPrefix) || out["expiresAt"] != float64(0) {
		t.Fatalf("issue: %d %v", status, out)
	}
	if code := edgeToken(c, token); code != http.StatusNoContent {
		t.Fatalf("token rejected: %d", code)
	}
	_, listed := call(t, c, true, "GET", "/v1/app-access/web/tokens", nil, "")
	if strings.Contains(stringify(listed), token) || strings.Contains(stringify(listed), appaccess.HashAccessToken(token)) {
		t.Fatal("token list exposes the secret or its hash")
	}
	for _, event := range c.state.Events {
		if strings.Contains(event.Message, token) {
			t.Fatal("token logged")
		}
	}
	id, _ := out["id"].(string)
	if status, _ := call(t, c, true, "DELETE", "/v1/app-access/web/tokens/"+id, nil, ""); status != 200 {
		t.Fatal("revoke-token failed")
	}
	if code := edgeToken(c, token); code != http.StatusUnauthorized {
		t.Fatalf("revoked token accepted: %d", code)
	}
	if status, _ := call(t, c, true, "PUT", "/v1/app-access/web/invites/a@x.com/tokens", nil, ""); status != 200 {
		t.Fatal("grant-tokens failed")
	}
	if status, _ := call(t, c, true, "PUT", "/v1/app-access/web/invites/nobody@x.com/tokens", nil, ""); status == 200 {
		t.Fatal("granted tokens to an uninvited address")
	}
	_, out = call(t, c, true, "POST", "/v1/app-access/web/tokens", map[string]any{"email": "a@x.com"}, "")
	token, _ = out["token"].(string)
	if status, _ := call(t, c, true, "DELETE", "/v1/app-access/web/invites/a@x.com", nil, ""); status != 200 {
		t.Fatal("revoke invite failed")
	}
	if code := edgeToken(c, token); code != http.StatusUnauthorized {
		t.Fatalf("token survived invite revocation: %d", code)
	}
}

func TestCronInternalCredentialIsScopedToOwnApp(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
	c.opts.EmailEnrollment = &emailauth.Service{Sender: &accessMail{}}
	c.initializeAppAccess()
	if err := c.recordAppAccess(tokenProject()); err != nil {
		t.Fatal(err)
	}
	own, _ := http.NewRequest("POST", "https://web.example.test/run", nil)
	if !c.attachInternalAccess(own, "web") || edgeToken(c, own.Header.Get(appaccess.TokenHeader)) != http.StatusNoContent {
		t.Fatal("scheduled trigger cannot reach its own app")
	}
	other, _ := http.NewRequest("POST", "https://web.example.test/run", nil)
	if c.attachInternalAccess(other, "cron-elsewhere") || other.Header.Get(appaccess.TokenHeader) != "" {
		t.Fatal("another app's schedule received a credential")
	}
	foreign, _ := http.NewRequest("POST", "https://elsewhere.example.test/run", nil)
	if c.attachInternalAccess(foreign, "web") {
		t.Fatal("credential attached to a foreign host")
	}
}

func stringify(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}
