package appaccess

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"html/template"
	"net/http"
	"time"

	"hostlier/internal/model"
)

// tokenTTLChoices are the lifetimes offered on the self-service page; the server re-validates the value.
var tokenTTLChoices = []struct{ Value, Label string }{{"7d", "7 days"}, {"30d", "30 days"}, {"90d", "90 days"}, {"365d", "1 year"}, {"never", "Never expires"}}

type tokenPage struct {
	Display, Action, CSRF, Error, Email, Created string
	Tokens                                       []tokenRow
	Choices                                      []struct{ Value, Label string }
}

type tokenRow struct{ ID, Name, Expires, LastUsed string }

// serveTokens lets a signed-in invitee with token permission create, list and revoke personal tokens.
// Everyone else gets 403 and no token UI.
func (s *Service) serveTokens(w http.ResponseWriter, r *http.Request, app, base string) {
	cookie := ""
	if c, err := r.Cookie(CookieName(app)); err == nil {
		cookie = c.Value
	}
	email, ok := s.ParseSession(app, cookie)
	if ok {
		invited, err := s.Store.AppAccessInvited(app, email)
		ok = err == nil && invited
	}
	if !ok || !s.CanMintTokens(app, email) {
		http.Error(w, "Access tokens are not available for this account.", http.StatusForbidden)
		return
	}
	page := tokenPage{Display: s.displayName(app), Action: actionPrefix(base) + "tokens", CSRF: s.csrf(app, cookie), Email: maskEmail(email), Choices: tokenTTLChoices}
	if r.Method == http.MethodPost {
		if !hmac.Equal([]byte(r.PostFormValue("csrf")), []byte(page.CSRF)) {
			http.Error(w, "Cross-site request refused", http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case PathPrefix + "tokens":
			ttl, err := ParseTokenTTL(r.PostFormValue("ttl"))
			if err == nil {
				page.Created, _, err = s.IssueToken(app, email, r.PostFormValue("name"), ttl, "self:"+email)
			}
			if err != nil {
				page.Error = err.Error()
			}
		case PathPrefix + "tokens/revoke":
			if ts, ok := s.tokens(); ok {
				_, _ = ts.RevokeAppAccessToken(app, email, r.PostFormValue("id"))
			}
		default:
			http.NotFound(w, r)
			return
		}
	} else if r.URL.Path != PathPrefix+"tokens" {
		http.NotFound(w, r)
		return
	}
	ts, _ := s.tokens()
	list, err := ts.AppAccessTokens(app, email)
	if err != nil {
		http.Error(w, "Tokens are unavailable", http.StatusServiceUnavailable)
		return
	}
	for _, t := range list {
		page.Tokens = append(page.Tokens, tokenRow{ID: t.ID, Name: t.Name, Expires: tokenTime(t.ExpiresAt, "Never"), LastUsed: tokenTime(t.LastUsedAt, "Never used")})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	_ = tokenPages.Execute(w, page)
}

// csrf binds form posts to the visitor's session, on top of SameSite=Lax and the Origin check.
func (s *Service) csrf(app, cookie string) string {
	mac := hmac.New(sha256.New, s.sessionKey)
	mac.Write([]byte("hostlier-app-token-csrf-v1\x00" + app + "\x00" + cookie))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func tokenTime(ms int64, zero string) string {
	if ms == 0 {
		return zero
	}
	return time.UnixMilli(ms).UTC().Format("2006-01-02 15:04 UTC")
}

// signedInNext sends visitors of routes that do not accept browsers to the token page instead of a 401.
func (s *Service) signedInNext(app, host, base, next string) string {
	if route, ok := s.route(app, host, base); ok && !routeAccepts(route, model.AccessClientBrowser) {
		return actionPrefix(base) + "tokens"
	}
	return next
}

var tokenPages = template.Must(template.New("tokens").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex"><title>Access tokens for {{.Display}}</title>
<style>body{font:16px/1.5 system-ui,sans-serif;background:#f6f6f4;color:#1d1d1b;display:grid;place-items:center;min-height:100vh;margin:0}main{background:#fff;border:1px solid #e2e2dd;border-radius:10px;padding:2rem;width:min(34rem,92vw)}h1{font-size:1.2rem;margin:0 0 1rem}h2{font-size:1rem;margin:1.5rem 0 .5rem}label{display:block;font-size:.9rem;margin:.6rem 0 .3rem}input,select{box-sizing:border-box;width:100%;padding:.55rem;border:1px solid #c8c8c2;border-radius:6px;font:inherit}button{margin-top:1rem;padding:.5rem .9rem;border:0;border-radius:6px;background:#1d1d1b;color:#fff;font:inherit;cursor:pointer}table{width:100%;border-collapse:collapse;font-size:.9rem}td,th{text-align:left;padding:.35rem .25rem;border-bottom:1px solid #eee}td button{margin:0;padding:.25rem .6rem;background:#a3261b}code{display:block;word-break:break-all;background:#f1f1ec;padding:.6rem;border-radius:6px}p.note{color:#5a5a55;font-size:.9rem}p.error{color:#a3261b;font-size:.9rem}</style></head><body><main>
<h1>Access tokens for {{.Display}}</h1><p class="note">Signed in as {{.Email}}. Tokens let scripts and services reach this app: send <strong>Authorization: Bearer &lt;token&gt;</strong> or the <strong>Hostlier-Access-Token</strong> header.</p>
{{if .Error}}<p class="error">{{.Error}}</p>{{end}}
{{if .Created}}<h2>New token</h2><p class="note">Copy it now. It will not be shown again.</p><code>{{.Created}}</code>{{end}}
<h2>Create a token</h2><form method="post" action="{{.Action}}"><input type="hidden" name="csrf" value="{{.CSRF}}"><label for="name">Name</label><input id="name" name="name" maxlength="64" placeholder="ci"><label for="ttl">Expires</label><select id="ttl" name="ttl">{{range .Choices}}<option value="{{.Value}}"{{if eq .Value "30d"}} selected{{end}}>{{.Label}}</option>{{end}}</select><button type="submit">Create token</button></form>
<h2>Your tokens</h2>{{if .Tokens}}<table><tr><th>Name</th><th>Expires</th><th>Last used</th><th></th></tr>{{range .Tokens}}<tr><td>{{.Name}}</td><td>{{.Expires}}</td><td>{{.LastUsed}}</td><td><form method="post" action="{{$.Action}}/revoke"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="id" value="{{.ID}}"><button type="submit">Revoke</button></form></td></tr>{{end}}</table>{{else}}<p class="note">No tokens yet.</p>{{end}}
</main></body></html>`))
