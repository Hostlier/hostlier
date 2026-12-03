package appaccess

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"hostlier/internal/emailauth"
	"hostlier/internal/store"
)

type memoryStore struct {
	mu       sync.Mutex
	settings map[string]store.AppAccessSettings
	invites  map[string]bool
	links    map[string][3]any
	fail     bool
}

func newMemoryStore() *memoryStore {
	return &memoryStore{settings: map[string]store.AppAccessSettings{"web": {SessionTTL: time.Hour, Routes: []store.AccessRoute{{Host: "web.example.test", Base: "/"}}}}, invites: map[string]bool{"web\x00a@x.com": true}, links: map[string][3]any{}}
}

var errStore = errors.New("store down")

func (m *memoryStore) AppAccess(app string) (store.AppAccessSettings, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return store.AppAccessSettings{}, false, errStore
	}
	s, ok := m.settings[app]
	return s, ok, nil
}
func (m *memoryStore) AppAccessInvited(app, email string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return false, errStore
	}
	return m.invites[app+"\x00"+email], nil
}
func (m *memoryStore) CreateAppAccessLink(hash, app, email string, expires time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.links[hash] = [3]any{app, email, expires}
	return nil
}
func (m *memoryStore) AppAccessLink(hash string, now time.Time) (string, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.links[hash]
	if !ok || !now.Before(l[2].(time.Time)) {
		return "", "", store.ErrAccessLinkInvalid
	}
	return l[0].(string), l[1].(string), nil
}
func (m *memoryStore) ConsumeAppAccessLink(hash string, now time.Time) (string, string, error) {
	app, email, err := m.AppAccessLink(hash, now)
	m.mu.Lock()
	delete(m.links, hash)
	m.mu.Unlock()
	return app, email, err
}

type capture struct{ sent []emailauth.Message }

func (c *capture) Send(_ context.Context, m emailauth.Message) error {
	c.sent = append(c.sent, m)
	return nil
}

func fixture() (*Service, *memoryStore, *capture, *time.Time) {
	st, mail := newMemoryStore(), &capture{}
	s := New(st, mail, []byte("0123456789abcdef0123456789abcdef"))
	now := time.Unix(1_700_000_000, 0)
	s.Now = func() time.Time { return now }
	return s, st, mail, &now
}

func TestSessionRejectsTamperExpiryAndOtherApps(t *testing.T) {
	s, _, _, now := fixture()
	value := s.IssueSession("web", "a@x.com", now.Add(time.Hour))
	if email, ok := s.ParseSession("web", value); !ok || email != "a@x.com" {
		t.Fatal("valid session rejected")
	}
	if _, ok := s.ParseSession("other", value); ok {
		t.Fatal("session reused for another app")
	}
	payload, sig, _ := strings.Cut(value, ".")
	forged := s.IssueSession("web", "b@x.com", now.Add(time.Hour))
	forgedPayload, _, _ := strings.Cut(forged, ".")
	if _, ok := s.ParseSession("web", forgedPayload+"."+sig); ok {
		t.Fatal("swapped payload accepted")
	}
	if _, ok := s.ParseSession("web", payload+"."+sig[:len(sig)-2]+"AA"); ok {
		t.Fatal("tampered signature accepted")
	}
	other := New(newMemoryStore(), nil, []byte("another-key-another-key-another-"))
	other.Now = s.Now
	if _, ok := other.ParseSession("web", value); ok {
		t.Fatal("session accepted under a different key")
	}
	*now = now.Add(2 * time.Hour)
	if _, ok := s.ParseSession("web", value); ok {
		t.Fatal("expired session accepted")
	}
}

func TestAllowedRevalidatesInviteAndFailsClosed(t *testing.T) {
	s, st, _, now := fixture()
	cookie := s.IssueSession("web", "a@x.com", now.Add(time.Hour))
	if !s.Allowed("web", "web.example.test", "/", cookie) {
		t.Fatal("invited session denied")
	}
	if s.Allowed("web", "evil.example.test", "/", cookie) || s.Allowed("web", "web.example.test", "/other", cookie) || s.Allowed("", "web.example.test", "/", cookie) {
		t.Fatal("unknown route allowed")
	}
	st.invites["web\x00a@x.com"] = false
	if s.Allowed("web", "web.example.test", "/", cookie) {
		t.Fatal("revoked session allowed")
	}
	st.invites["web\x00a@x.com"] = true
	st.fail = true
	if s.Allowed("web", "web.example.test", "/", cookie) {
		t.Fatal("store failure allowed")
	}
}

func TestCodeIsSingleUseAndAttemptBounded(t *testing.T) {
	s, _, mail, _ := fixture()
	id, err := s.Begin(context.Background(), "web", "A@x.com", "web.example.test", "")
	if err != nil || len(mail.sent) != 1 || mail.sent[0].Purpose != emailauth.PurposeAppAccess {
		t.Fatal(err, mail.sent)
	}
	code := mail.sent[0].Code
	if _, err := s.Verify("other", id, code); err == nil {
		t.Fatal("code accepted for another app")
	}
	if email, err := s.Verify("web", id, code); err != nil || email != "a@x.com" {
		t.Fatal(email, err)
	}
	if _, err := s.Verify("web", id, code); err == nil {
		t.Fatal("code reused")
	}

	s2, _, mail2, _ := fixture()
	id, _ = s2.Begin(context.Background(), "web", "a@x.com", "h", "")
	for i := 0; i < MaxCodeAttempts; i++ {
		s2.Verify("web", id, "not-it")
	}
	if _, err := s2.Verify("web", id, mail2.sent[0].Code); err == nil {
		t.Fatal("code accepted after attempt budget")
	}
}

func TestCodeExpiresAndUninvitedGetsNoMail(t *testing.T) {
	s, _, mail, now := fixture()
	id, _ := s.Begin(context.Background(), "web", "stranger@x.com", "h", "")
	if id == "" || len(mail.sent) != 0 {
		t.Fatal("uninvited address must look identical and receive nothing")
	}
	id, _ = s.Begin(context.Background(), "web", "a@x.com", "h", "")
	*now = now.Add(CodeTTL)
	if _, err := s.Verify("web", id, mail.sent[0].Code); err == nil {
		t.Fatal("expired code accepted")
	}
}

func TestInviteLinkIsSingleUseAndExpires(t *testing.T) {
	s, st, mail, now := fixture()
	token, _, err := s.NewLink("web", "a@x.com")
	if err != nil {
		t.Fatal(err)
	}
	if len(st.links) != 1 {
		t.Fatal("link not stored")
	}
	for hash := range st.links {
		if strings.Contains(hash, token) {
			t.Fatal("raw token stored")
		}
	}
	if email, ok := s.LinkEmail("web", token); !ok || email != "a@x.com" {
		t.Fatal("link not resolved")
	}
	if _, ok := s.LinkEmail("other", token); ok {
		t.Fatal("link resolved for another app")
	}
	id, _ := s.Begin(context.Background(), "web", "a@x.com", "h", HashToken(token))
	if _, err := s.Verify("web", id, mail.sent[0].Code); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.LinkEmail("web", token); ok {
		t.Fatal("link reusable after sign-in")
	}
	expiring, _, _ := s.NewLink("web", "a@x.com")
	*now = now.Add(LinkTTL)
	if _, ok := s.LinkEmail("web", expiring); ok {
		t.Fatal("expired link resolved")
	}
}

func edgeRequest(method, target string, body url.Values) *http.Request {
	var r *http.Request
	if body != nil {
		r = httptest.NewRequest(method, target, strings.NewReader(body.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	r.Host = "web.example.test"
	r.Header.Set(AppHeader, "web")
	r.Header.Set(BaseHeader, "/")
	return r
}

func TestCheckEndpointFailsClosed(t *testing.T) {
	s, st, _, now := fixture()
	cookie := &http.Cookie{Name: CookieName("web"), Value: s.IssueSession("web", "a@x.com", now.Add(time.Hour))}
	cases := map[string]func(*http.Request){
		"no cookie":    func(r *http.Request) {},
		"garbage":      func(r *http.Request) { r.AddCookie(&http.Cookie{Name: CookieName("web"), Value: "x.y"}) },
		"other cookie": func(r *http.Request) { r.AddCookie(&http.Cookie{Name: CookieName("api"), Value: cookie.Value}) },
		"no app":       func(r *http.Request) { r.AddCookie(cookie); r.Header.Del(AppHeader) },
	}
	for name, mutate := range cases {
		r := edgeRequest("GET", CheckPath, nil)
		mutate(r)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	r := edgeRequest("GET", CheckPath, nil)
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent {
		t.Fatalf("valid session: %d", w.Code)
	}
	st.fail = true
	w = httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("store failure: %d", w.Code)
	}
}

func TestSignInPagesSetSecureCookie(t *testing.T) {
	s, _, mail, _ := fixture()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, edgeRequest("GET", PathPrefix+"?next=/docs?a=1&b=2", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `value="/docs?a=1&amp;b=2"`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, edgeRequest("POST", PathPrefix+"code", url.Values{"email": {"a@x.com"}, "next": {"/docs"}}))
	if w.Code != 200 || len(mail.sent) != 1 {
		t.Fatalf("%d %v", w.Code, mail.sent)
	}
	id := strings.SplitN(strings.SplitN(w.Body.String(), `name="id" value="`, 2)[1], `"`, 2)[0]
	cross := edgeRequest("POST", PathPrefix+"verify", url.Values{"id": {id}, "code": {mail.sent[0].Code}, "next": {"/docs"}})
	cross.Header.Set("Origin", "https://evil.example")
	w = httptest.NewRecorder()
	s.ServeHTTP(w, cross)
	if w.Code != http.StatusForbidden {
		t.Fatalf("cross-site verify: %d", w.Code)
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, edgeRequest("POST", PathPrefix+"verify", url.Values{"id": {id}, "code": {mail.sent[0].Code}, "next": {"/docs"}}))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/docs" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	set := w.Result().Cookies()
	if len(set) != 1 || !set[0].HttpOnly || !set[0].Secure || set[0].SameSite != http.SameSiteLaxMode || set[0].Path != "/" {
		t.Fatalf("%+v", set)
	}
	unknown := edgeRequest("GET", PathPrefix, nil)
	unknown.Host = "elsewhere.example.test"
	w = httptest.NewRecorder()
	s.ServeHTTP(w, unknown)
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown host: %d", w.Code)
	}
}

func TestSafeNextStaysOnAppPath(t *testing.T) {
	for next, want := range map[string]string{
		"/app/x":                 "/app/x",
		"/app":                   "/app",
		"//evil.example":         "/app",
		"https://evil.example":   "/app",
		"/other":                 "/app",
		"/app/.hostlier/access/": "/app",
		"/app\\x":                "/app",
	} {
		if got := safeNext("/app", next); got != want {
			t.Errorf("%q -> %q", next, got)
		}
	}
}
