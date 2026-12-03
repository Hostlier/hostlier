package controller

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"hostlier/internal/appaccess"
	"hostlier/internal/emailauth"
	"hostlier/internal/model"
)

type accessMail struct{ sent []emailauth.Message }

func (m *accessMail) Send(_ context.Context, msg emailauth.Message) error {
	m.sent = append(m.sent, msg)
	return nil
}

func inviteProject() model.Project {
	return model.Project{Version: 1, Name: "web", Image: "nginx", Port: 80, Route: "https://web.example.test", Access: &model.AccessPolicy{Mode: model.AccessInvite, Invites: []string{"a@x.com"}}}
}

func edgeCheck(c *Controller, app, cookie string) int {
	r := httptest.NewRequest("GET", appaccess.CheckPath, nil)
	r.Host = "web.example.test"
	r.Header.Set(appaccess.AppHeader, app)
	r.Header.Set(appaccess.BaseHeader, "/")
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: appaccess.CookieName(app), Value: cookie})
	}
	w := httptest.NewRecorder()
	c.Handler().ServeHTTP(w, r)
	return w.Code
}

func TestInviteOnlyDeployRequiresEmailDelivery(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
	if err := c.recordAppAccess(inviteProject()); err == nil {
		t.Fatal("invite-only app recorded without email delivery")
	}
	if err := c.checkAppAccessDelivery(project()); err != nil {
		t.Fatalf("public app rejected: %v", err)
	}
}

func TestAppAccessCheckFailsClosedAndRevokesInstantly(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
	if code := edgeCheck(c, "web", ""); code != http.StatusUnauthorized {
		t.Fatalf("undeployed app: %d", code)
	}
	c.opts.EmailEnrollment = &emailauth.Service{Sender: &accessMail{}}
	c.initializeAppAccess()
	if err := c.recordAppAccess(inviteProject()); err != nil {
		t.Fatal(err)
	}
	cookie := c.appAccess.IssueSession("web", "a@x.com", time.Now().Add(time.Hour))
	if code := edgeCheck(c, "web", ""); code != http.StatusUnauthorized {
		t.Fatalf("no session: %d", code)
	}
	if code := edgeCheck(c, "web", cookie); code != http.StatusNoContent {
		t.Fatalf("invited session: %d", code)
	}
	restarted := &Controller{store: c.store, opts: c.opts}
	restarted.initializeAppAccess()
	if code := edgeCheck(restarted, "web", cookie); code != http.StatusNoContent {
		t.Fatalf("session lost across a controller restart: %d", code)
	}
	if status, out := call(t, c, true, "DELETE", "/v1/app-access/web/invites/a@x.com", nil, ""); status != 200 {
		t.Fatalf("revoke: %d %v", status, out)
	}
	if code := edgeCheck(c, "web", cookie); code != http.StatusUnauthorized {
		t.Fatalf("revoked session: %d", code)
	}
	if status, out := call(t, c, true, "POST", "/v1/app-access/web/invites", map[string]any{"email": "b@x.com", "link": true}, ""); status != 200 || out["link"] == nil {
		t.Fatalf("invite: %d %v", status, out)
	}
	if status, _ := call(t, c, true, "GET", "/v1/app-access/web/invites", nil, ""); status != 200 {
		t.Fatalf("list: %d", status)
	}
	if status, _ := call(t, c, true, "GET", "/v1/app-access/other/invites", nil, ""); status == 200 {
		t.Fatal("listed invites for an app that is not invite-only")
	}
}
