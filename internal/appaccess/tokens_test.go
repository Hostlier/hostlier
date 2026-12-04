package appaccess

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"hostlier/internal/store"
)

func tokenFixture(t *testing.T, clients []string) (*Service, *store.Store, *time.Time) {
	t.Helper()
	state := map[string]string{}
	st, err := store.Open(t.TempDir(), &state)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_700_000_000, 0)
	settings := store.AppAccessSettings{SessionTTL: time.Hour, Routes: []store.AccessRoute{{Host: "web.example.test", Base: "/", Clients: clients}}}
	if err := st.SetAppAccess("web", settings, []string{"a@x.com"}, now); err != nil {
		t.Fatal(err)
	}
	s := New(st, nil, []byte("0123456789abcdef0123456789abcdef"))
	s.Now = func() time.Time { return now }
	return s, st, &now
}

func check(s *Service, mutate func(*http.Request)) int {
	r := edgeRequest("GET", CheckPath, nil)
	mutate(r)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w.Code
}

func TestCheckAcceptsCookieOrTokenPerClients(t *testing.T) {
	s, st, now := tokenFixture(t, []string{"browser", "token"})
	token, record, err := s.IssueToken("web", "a@x.com", "ci", time.Hour, "operator")
	if err != nil || !strings.HasPrefix(token, TokenPrefix) || record.Hash != "" {
		t.Fatal(token, record, err)
	}
	cookie := &http.Cookie{Name: CookieName("web"), Value: s.IssueSession("web", "a@x.com", now.Add(time.Hour))}
	cases := map[string]struct {
		mutate func(*http.Request)
		want   int
	}{
		"neither":        {func(r *http.Request) {}, 401},
		"cookie":         {func(r *http.Request) { r.AddCookie(cookie) }, 204},
		"bearer":         {func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }, 204},
		"header":         {func(r *http.Request) { r.Header.Set(TokenHeader, token) }, 204},
		"wrong token":    {func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token+"x") }, 401},
		"other bearer":   {func(r *http.Request) { r.Header.Set("Authorization", "Bearer not-ours") }, 401},
		"internal":       {func(r *http.Request) { r.Header.Set(TokenHeader, s.InternalCredential("web")) }, 204},
		"internal other": {func(r *http.Request) { r.Header.Set(TokenHeader, s.InternalCredential("api")) }, 401},
	}
	for name, c := range cases {
		if got := check(s, c.mutate); got != c.want {
			t.Errorf("%s: got %d want %d", name, got, c.want)
		}
	}
	bearer := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }
	*now = now.Add(2 * time.Hour)
	if got := check(s, bearer); got != 401 {
		t.Fatalf("expired token accepted: %d", got)
	}
	never, _, _ := s.IssueToken("web", "a@x.com", "svc", 0, "operator")
	*now = now.Add(5 * 365 * 24 * time.Hour)
	if got := check(s, func(r *http.Request) { r.Header.Set(TokenHeader, never) }); got != 204 {
		t.Fatalf("non-expiring token rejected: %d", got)
	}
	if _, err := st.RevokeAppAccess("web", "a@x.com"); err != nil {
		t.Fatal(err)
	}
	if got := check(s, func(r *http.Request) { r.Header.Set(TokenHeader, never) }); got != 401 {
		t.Fatalf("token survived invite revocation: %d", got)
	}
}

func TestCheckHonorsRouteClients(t *testing.T) {
	s, _, now := tokenFixture(t, []string{"token"})
	cookie := &http.Cookie{Name: CookieName("web"), Value: s.IssueSession("web", "a@x.com", now.Add(time.Hour))}
	if got := check(s, func(r *http.Request) { r.AddCookie(cookie) }); got != 401 {
		t.Fatalf("cookie accepted on token-only route: %d", got)
	}
	legacy, _, _ := tokenFixture(t, nil)
	token, _, _ := legacy.IssueToken("web", "a@x.com", "", time.Hour, "operator")
	if got := check(legacy, func(r *http.Request) { r.Header.Set(TokenHeader, token) }); got != 401 {
		t.Fatalf("token accepted on route recorded before clients existed: %d", got)
	}
	s.IssueToken("web", "a@x.com", "", time.Hour, "operator")
	if _, _, err := s.IssueToken("web", "a@x.com", "", 400*24*time.Hour, "operator"); err == nil {
		t.Fatal("ttl above 365d accepted")
	}
}

func TestParseTokenTTL(t *testing.T) {
	for raw, want := range map[string]time.Duration{"": DefaultTokenTTL, "30d": DefaultTokenTTL, "never": 0, "365d": MaxTokenTTL, "12h": 12 * time.Hour} {
		if got, err := ParseTokenTTL(raw); err != nil || got != want {
			t.Errorf("%q: %v %v", raw, got, err)
		}
	}
	for _, raw := range []string{"366d", "0d", "-1h", "1m", "forever"} {
		if _, err := ParseTokenTTL(raw); err == nil {
			t.Errorf("%q accepted", raw)
		}
	}
}

func TestSelfServiceTokensRequirePermission(t *testing.T) {
	s, st, now := tokenFixture(t, []string{"browser"})
	cookie := &http.Cookie{Name: CookieName("web"), Value: s.IssueSession("web", "a@x.com", now.Add(time.Hour))}
	get := func() *httptest.ResponseRecorder {
		r := edgeRequest("GET", PathPrefix+"tokens", nil)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	if w := get(); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "Create token") {
		t.Fatalf("no permission: %d %s", w.Code, w.Body.String())
	}
	anonymous := httptest.NewRecorder()
	s.ServeHTTP(anonymous, edgeRequest("GET", PathPrefix+"tokens", nil))
	if anonymous.Code != http.StatusForbidden {
		t.Fatalf("anonymous: %d", anonymous.Code)
	}
	st.SetAppAccessTokenPermission("web", "a@x.com", true)
	w := get()
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Create token") {
		t.Fatalf("with permission: %d", w.Code)
	}
	csrf := s.csrf("web", cookie.Value)
	post := func(path string, form url.Values) *httptest.ResponseRecorder {
		r := edgeRequest("POST", path, form)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	if w := post(PathPrefix+"tokens", url.Values{"name": {"laptop"}, "ttl": {"never"}}); w.Code != http.StatusForbidden {
		t.Fatalf("missing csrf: %d", w.Code)
	}
	w = post(PathPrefix+"tokens", url.Values{"name": {"laptop"}, "ttl": {"never"}, "csrf": {csrf}})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), TokenPrefix) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("create: %d", w.Code)
	}
	list, _ := st.AppAccessTokens("web", "a@x.com")
	if len(list) != 1 || list[0].ExpiresAt != 0 || list[0].CreatedBy != "self:a@x.com" {
		t.Fatalf("%+v", list)
	}
	if w := get(); strings.Contains(w.Body.String(), TokenPrefix) {
		t.Fatal("token secret shown again")
	}
	post(PathPrefix+"tokens/revoke", url.Values{"id": {list[0].ID}, "csrf": {csrf}})
	if list, _ := st.AppAccessTokens("web", ""); len(list) != 0 {
		t.Fatal("revoke failed")
	}
}
