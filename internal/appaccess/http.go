package appaccess

import (
	"crypto/hmac"
	"html/template"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const maxFormBodyBytes = 16384

// ServeHTTP answers the edge check and the sign-in pages under PathPrefix.
// The edge strips the app's route prefix and sets AppHeader and BaseHeader, overwriting client values.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	app, base, host := r.Header.Get(AppHeader), r.Header.Get(BaseHeader), requestHost(r)
	if r.URL.Path == CheckPath {
		cookie := ""
		if c, err := r.Cookie(CookieName(app)); err == nil {
			cookie = c.Value
		}
		if s.Decide(app, host, base, cookie, presentedToken(r)) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if !s.routeKnown(app, host, base) {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodPost {
		if !sameOrigin(r, host) {
			http.Error(w, "Cross-site request refused", http.StatusForbidden)
			return
		}
		if ct := r.Header.Get("Content-Type"); ct != "" {
			media, _, err := mime.ParseMediaType(ct)
			if err != nil || strings.HasPrefix(media, "multipart/") || media != "application/x-www-form-urlencoded" {
				http.Error(w, "Unsupported content type", http.StatusUnsupportedMediaType)
				return
			}
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxFormBodyBytes)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Request body too large or malformed", http.StatusRequestEntityTooLarge)
			return
		}
	}
	page := pageData{App: app, Display: s.displayName(app), Action: actionPrefix(base), Next: safeNext(base, rawNext(r)), Expires: friendlyDuration(s.Settings.CodeTTL)}
	if r.Method == http.MethodPost {
		page.Next = safeNext(base, r.PostFormValue("next"))
	}
	switch {
	case r.URL.Path == PathPrefix+"tokens" || r.URL.Path == PathPrefix+"tokens/revoke":
		s.serveTokens(w, r, app, base)
	case r.Method == http.MethodGet && r.URL.Path == PathPrefix:
		s.render(w, http.StatusOK, "email", page)
	case r.Method == http.MethodGet && r.URL.Path == PathPrefix+"link":
		page.Token = r.URL.Query().Get("t")
		email, ok := s.LinkEmail(app, page.Token)
		if !ok {
			page.Error = "This invite link is invalid, expired or already used."
			s.render(w, http.StatusGone, "email", page)
			return
		}
		page.Email = maskEmail(email)
		s.render(w, http.StatusOK, "link", page)
	case r.Method == http.MethodPost && r.URL.Path == PathPrefix+"code":
		s.sendCode(w, r, page, host)
	case r.Method == http.MethodPost && r.URL.Path == PathPrefix+"link":
		page.Token = r.PostFormValue("t")
		email, ok := s.LinkEmail(app, page.Token)
		if !ok {
			page.Error = "This invite link is invalid, expired or already used."
			s.render(w, http.StatusGone, "email", page)
			return
		}
		page.ID, page.Error = s.begin(r, app, email, host, HashToken(page.Token))
		page.Email = maskEmail(email)
		s.render(w, http.StatusOK, "code", page)
	case r.Method == http.MethodPost && r.URL.Path == PathPrefix+"verify":
		s.verify(w, r, page, base)
	case r.Method == http.MethodPost && r.URL.Path == PathPrefix+"signout":
		if c, err := r.Cookie(CookieName(app)); err == nil && c.Value != "" {
			if _, valid := s.ParseSession(app, c.Value); valid && !hmac.Equal([]byte(r.PostFormValue("csrf")), []byte(s.csrf(app, c.Value))) {
				http.Error(w, "Cross-site request refused", http.StatusForbidden)
				return
			}
		}
		http.SetCookie(w, sessionCookie(app, base, "", -1))
		page.Error = "You are signed out."
		s.render(w, http.StatusOK, "email", page)
	default:
		http.NotFound(w, r)
	}
}

func (s *Service) sendCode(w http.ResponseWriter, r *http.Request, page pageData, host string) {
	email := r.PostFormValue("email")
	page.ID, page.Error = s.begin(r, page.App, email, host, "")
	if page.ID == "" {
		s.render(w, http.StatusBadRequest, "email", page)
		return
	}
	page.Email = maskEmail(strings.ToLower(strings.TrimSpace(email)))
	s.render(w, http.StatusOK, "code", page)
}

func (s *Service) begin(r *http.Request, app, email, host, linkHash string) (string, string) {
	id, err := s.beginWithKey(r.Context(), app, email, host, linkHash, clientIPKey(r))
	if err != nil {
		return id, err.Error()
	}
	return id, ""
}

func (s *Service) verify(w http.ResponseWriter, r *http.Request, page pageData, base string) {
	page.ID = r.PostFormValue("id")
	email, err := s.verifyWithKey(page.App, page.ID, r.PostFormValue("code"), clientIPKey(r))
	ttl, ok := s.SessionTTL(page.App)
	if err != nil || !ok {
		page.Error = "That code is invalid or expired. Request a new one."
		s.render(w, http.StatusUnauthorized, "email", page)
		return
	}
	http.SetCookie(w, sessionCookie(page.App, base, s.IssueSession(page.App, email, s.Now().Add(ttl)), int(ttl.Seconds())))
	http.Redirect(w, r, s.signedInNext(page.App, requestHost(r), base, page.Next), http.StatusSeeOther)
}

func sessionCookie(app, base, value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: CookieName(app), Value: value, Path: base, MaxAge: maxAge, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode}
}

func requestHost(r *http.Request) string {
	host := strings.ToLower(r.Host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return host
}

func clientIPKey(r *http.Request) string {
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		ip = r.RemoteAddr
	}
	if parsed := net.ParseIP(ip); parsed != nil && parsed.IsLoopback() {
		if xff := strings.Join(r.Header.Values("X-Forwarded-For"), ","); xff != "" {
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				candidate := strings.TrimSpace(parts[i])
				if cip := net.ParseIP(candidate); cip != nil && !cip.IsLoopback() {
					return cip.String()
				}
			}
		}
	}
	return ip
}

// sameOrigin refuses cross-site form posts using Sec-Fetch-Site and exact scheme + host Origin matching.
func sameOrigin(r *http.Request, host string) bool {
	if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs == "cross-site" {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	if origin == "null" {
		return false
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	if parsed.Scheme != "https" {
		return false
	}
	if _, reqPort, err := net.SplitHostPort(r.Host); err == nil && reqPort != "" && reqPort != "443" {
		return strings.EqualFold(parsed.Host, r.Host)
	}
	return strings.EqualFold(parsed.Hostname(), host) && (parsed.Port() == "" || parsed.Port() == "443")
}

func actionPrefix(base string) string { return strings.TrimSuffix(base, "/") + PathPrefix }

// rawNext reads next verbatim because the edge appends the original request URI unencoded.
func rawNext(r *http.Request) string {
	if value, ok := strings.CutPrefix(r.URL.RawQuery, "next="); ok {
		return value
	}
	return ""
}

// safeNext keeps post-sign-in redirects on the app's own path, never another site.
func safeNext(base, next string) string {
	if next == "" || len(next) > 2048 || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.ContainsAny(next, "\\\r\n\t") {
		return base
	}
	if base != "/" && next != base && !strings.HasPrefix(next, strings.TrimSuffix(base, "/")+"/") {
		return base
	}
	if strings.HasPrefix(next, actionPrefix(base)) {
		return base
	}
	return next
}

func maskEmail(email string) string {
	local, domain, ok := strings.Cut(email, "@")
	if !ok || local == "" {
		return email
	}
	return local[:1] + "***@" + domain
}

type pageData struct {
	App, Action, Next, Token, ID, Email, Error string
	Display, Expires                           string
}

func (s *Service) render(w http.ResponseWriter, status int, name string, data pageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	pages.ExecuteTemplate(w, name, data)
}

var pages = template.Must(template.New("").Parse(`
{{define "head"}}<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex"><title>Sign in to {{.Display}}</title>
<style>body{font:16px/1.5 system-ui,sans-serif;background:#f6f6f4;color:#1d1d1b;display:grid;place-items:center;min-height:100vh;margin:0}main{background:#fff;border:1px solid #e2e2dd;border-radius:10px;padding:2rem;width:min(22rem,90vw)}h1{font-size:1.2rem;margin:0 0 1rem}label{display:block;font-size:.9rem;margin-bottom:.3rem}input{box-sizing:border-box;width:100%;padding:.55rem;border:1px solid #c8c8c2;border-radius:6px;font:inherit}button{margin-top:1rem;width:100%;padding:.6rem;border:0;border-radius:6px;background:#1d1d1b;color:#fff;font:inherit;cursor:pointer}p.note{color:#5a5a55;font-size:.9rem}p.error{color:#a3261b;font-size:.9rem}</style></head><body><main><h1>Sign in to {{.Display}}</h1>{{if .Error}}<p class="error">{{.Error}}</p>{{end}}{{end}}
{{define "foot"}}</main></body></html>{{end}}
{{define "email"}}{{template "head" .}}<p class="note">This site is invite-only. Enter the email address you were invited with and we will send you a code.</p><form method="post" action="{{.Action}}code"><input type="hidden" name="next" value="{{.Next}}"><label for="email">Email</label><input id="email" name="email" type="email" autocomplete="email" required autofocus><button type="submit">Send code</button></form>{{template "foot" .}}{{end}}
{{define "link"}}{{template "head" .}}<p class="note">You were invited as <strong>{{.Email}}</strong>. We will email a code to that address to confirm it is you.</p><form method="post" action="{{.Action}}link"><input type="hidden" name="t" value="{{.Token}}"><input type="hidden" name="next" value="{{.Next}}"><button type="submit">Email me a code</button></form>{{template "foot" .}}{{end}}
{{define "code"}}{{template "head" .}}<p class="note">If {{.Email}} is invited, a code is on its way. It expires in {{.Expires}}.</p><form method="post" action="{{.Action}}verify"><input type="hidden" name="id" value="{{.ID}}"><input type="hidden" name="next" value="{{.Next}}"><label for="code">Code</label><input id="code" name="code" inputmode="numeric" autocomplete="one-time-code" pattern="[0-9]{6}" maxlength="6" required autofocus><button type="submit">Sign in</button></form>{{template "foot" .}}{{end}}
`))

// friendlyDuration renders whole minutes or hours for the sign-in page ("10 minutes", "1 hour").
func friendlyDuration(d time.Duration) string {
	unit, n := "minute", int(d/time.Minute)
	if d >= time.Hour && d%time.Hour == 0 {
		unit, n = "hour", int(d/time.Hour)
	}
	if n == 1 {
		return "1 " + unit
	}
	return strconv.Itoa(n) + " " + unit + "s"
}
