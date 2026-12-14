// Package appaccess decides whether a visitor may reach an invite-only application.
// The edge only forwards; every decision, page and credential lives here.
package appaccess

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"hostlier/internal/emailauth"
	"hostlier/internal/model"
	"hostlier/internal/store"
)

// Defaults shipped so invite-only apps work with no tuning.
const (
	PathPrefix      = "/.hostlier/access/"
	CheckPath       = PathPrefix + "check"
	AppHeader       = "X-Hostlier-App"
	BaseHeader      = "X-Hostlier-Access-Base"
	CodeTTL         = 10 * time.Minute
	LinkTTL         = 7 * 24 * time.Hour
	MaxCodeAttempts = 5
	codeDigits      = 6
	cookiePrefix    = "hostlier_access_"
)

// Store is the subset of the controller store the access decisions read and write.
type Store interface {
	AppAccess(app string) (store.AppAccessSettings, bool, error)
	AppAccessInvited(app, email string) (bool, error)
	AppAccessLink(hash string, now time.Time) (string, string, error)
	ConsumeAppAccessLink(hash string, now time.Time) (string, string, error)
	CreateAppAccessLink(hash, app, email string, expires time.Time) error
}

type challenge struct {
	app, email, linkHash string
	digest               []byte
	expires              time.Time
	attempts             int
}

type budget struct {
	start, last time.Time
	count       int
}

// Service holds pending codes in memory; a restart only cancels unfinished sign-ins.
type Service struct {
	Store    Store
	Sender   emailauth.Sender
	Settings Settings
	Now      func() time.Time

	sessionKey []byte
	codeKey    []byte

	mu           sync.Mutex
	challenges   map[string]*challenge
	recipients   map[string]budget
	sendBuckets  map[string]budget
	guessBuckets map[string]budget
	sends        budget
	guesses      budget
}

// New builds a service. sessionKey must persist across restarts so sessions survive them.
// A nil sender is allowed so existing sessions keep working, but no code can be sent.
func New(st Store, sender emailauth.Sender, sessionKey []byte) *Service {
	codeKey := make([]byte, 32)
	if _, err := rand.Read(codeKey); err != nil {
		panic(err)
	}
	return &Service{
		Store:        st,
		Sender:       sender,
		Settings:     DefaultSettings(),
		Now:          time.Now,
		sessionKey:   append([]byte(nil), sessionKey...),
		codeKey:      codeKey,
		challenges:   map[string]*challenge{},
		recipients:   map[string]budget{},
		sendBuckets:  map[string]budget{},
		guessBuckets: map[string]budget{},
	}
}

// CookieName is per app so sessions for one invite-only app never unlock another on the same host.
func CookieName(app string) string { return cookiePrefix + app }

// IssueSession returns a signed cookie value binding app, email and expiry.
func (s *Service) IssueSession(app, email string, expires time.Time) string {
	payload := base64.RawURLEncoding.EncodeToString([]byte(app + "\n" + email + "\n" + strconv.FormatInt(expires.Unix(), 10)))
	return payload + "." + base64.RawURLEncoding.EncodeToString(s.sign(payload))
}

func (s *Service) sign(payload string) []byte {
	mac := hmac.New(sha256.New, s.sessionKey)
	mac.Write([]byte("hostlier-app-session-v1\x00"))
	mac.Write([]byte(payload))
	return mac.Sum(nil)
}

// ParseSession verifies signature, app binding and expiry; it does not check the invite list.
func (s *Service) ParseSession(app, value string) (string, bool) {
	payload, signature, found := strings.Cut(value, ".")
	if !found {
		return "", false
	}
	mac, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil || !hmac.Equal(mac, s.sign(payload)) {
		return "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return "", false
	}
	parts := strings.Split(string(raw), "\n")
	if len(parts) != 3 || parts[0] != app {
		return "", false
	}
	expires, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || !s.Now().Before(time.Unix(expires, 0)) {
		return "", false
	}
	return parts[1], true
}

// Allowed is the per-request decision for a browser session cookie. Any storage error denies.
func (s *Service) Allowed(app, host, base, cookie string) bool {
	return s.Decide(app, host, base, cookie, "")
}

// Decide admits a request carrying a session cookie or an access token, each only where the
// route's clients accept it. A controller-issued internal credential is accepted on every route.
func (s *Service) Decide(app, host, base, cookie, token string) bool {
	route, ok := s.route(app, host, base)
	if app == "" || !ok {
		return false
	}
	if token != "" {
		if s.verifyInternal(app, token) {
			return true
		}
		if routeAccepts(route, model.AccessClientToken) {
			if _, ok := s.VerifyToken(app, token); ok {
				return true
			}
		}
	}
	if cookie == "" || !routeAccepts(route, model.AccessClientBrowser) {
		return false
	}
	email, ok := s.ParseSession(app, cookie)
	if !ok {
		return false
	}
	invited, err := s.Store.AppAccessInvited(app, email)
	return err == nil && invited
}

// routeAccepts treats routes recorded before clients existed as browser-only, matching their old behavior.
func routeAccepts(route store.AccessRoute, client string) bool {
	if len(route.Clients) == 0 {
		return client == model.AccessClientBrowser
	}
	return slices.Contains(route.Clients, client)
}

// routeKnown binds edge-supplied identity to a route the controller deployed for that app.
func (s *Service) routeKnown(app, host, base string) bool {
	_, ok := s.route(app, host, base)
	return ok
}

func (s *Service) route(app, host, base string) (store.AccessRoute, bool) {
	settings, ok, err := s.Store.AppAccess(app)
	if err != nil || !ok {
		return store.AccessRoute{}, false
	}
	for _, route := range settings.Routes {
		if route.Host == host && route.Base == base {
			return route, true
		}
	}
	return store.AccessRoute{}, false
}

// SessionTTL returns the configured lifetime for an app.
func (s *Service) SessionTTL(app string) (time.Duration, bool) {
	settings, ok, err := s.Store.AppAccess(app)
	if err != nil || !ok || settings.SessionTTL <= 0 {
		return 0, false
	}
	return settings.SessionTTL, true
}

// NewLink creates a single-use invite link token; only its hash is stored.
func (s *Service) NewLink(app, email string) (string, time.Time, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	expires := s.Now().Add(s.Settings.LinkTTL)
	return token, expires, s.Store.CreateAppAccessLink(HashToken(token), app, email, expires)
}

// HashToken is the stored identity of a link token.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte("hostlier-app-invite-link-v1\x00" + token))
	return hex.EncodeToString(sum[:])
}

// LinkEmail resolves an unexpired link for its app without consuming it.
func (s *Service) LinkEmail(app, token string) (string, bool) {
	linkApp, email, err := s.Store.AppAccessLink(HashToken(token), s.Now())
	if err != nil || linkApp != app {
		return "", false
	}
	invited, err := s.Store.AppAccessInvited(app, email)
	return email, err == nil && invited
}

var errThrottled = errors.New("too many sign-in attempts; try again later")

func (s *Service) take(value *budget, window time.Duration, limit int) bool {
	now := s.Now()
	if now.Sub(value.start) >= window {
		*value = budget{start: now}
	}
	value.count++
	return value.count <= limit
}

func (s *Service) digest(id, app, email, code string) []byte {
	mac := hmac.New(sha256.New, s.codeKey)
	mac.Write([]byte(id + "\x00" + app + "\x00" + email + "\x00" + code))
	return mac.Sum(nil)
}

func randomID() string {
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		panic(err)
	}
	return hex.EncodeToString(raw)
}

func (s *Service) takePartitioned(buckets *map[string]budget, key string, window time.Duration, limit int) bool {
	if *buckets == nil {
		*buckets = map[string]budget{}
	}
	now := s.Now()
	if len(*buckets) > 4096 {
		for k, b := range *buckets {
			if now.Sub(b.start) >= window {
				delete(*buckets, k)
			}
		}
		if len(*buckets) > 4096 {
			for k := range *buckets {
				delete(*buckets, k)
				break
			}
		}
	}
	b := (*buckets)[key]
	ok := s.take(&b, window, limit)
	(*buckets)[key] = b
	return ok
}

// Begin sends a code to an invited address. Uninvited addresses get an identical-looking
// challenge ID and no email, so the page cannot be used to enumerate the invite list.
func (s *Service) Begin(ctx context.Context, app, email, site, linkHash string) (string, error) {
	return s.beginWithKey(ctx, app, email, site, linkHash, "")
}

func (s *Service) beginWithKey(ctx context.Context, app, email, site, linkHash, clientKey string) (string, error) {
	address, err := emailauth.Address(email)
	if err != nil {
		return "", errors.New("enter a valid email address")
	}
	id := randomID()
	bucketKey := app + "\x00" + address
	if clientKey != "" {
		bucketKey = app + "\x00ip:" + clientKey
	}
	s.mu.Lock()
	if !s.takePartitioned(&s.sendBuckets, bucketKey, time.Minute, 30) || !s.take(&s.sends, time.Minute, 600) {
		s.mu.Unlock()
		return "", errThrottled
	}
	s.mu.Unlock()
	invited, err := s.Store.AppAccessInvited(app, address)
	if err != nil || !invited || s.Sender == nil {
		return id, nil
	}
	s.mu.Lock()
	if !s.reserveRecipient(app + "\x00" + address) {
		s.mu.Unlock()
		return id, nil
	}
	number, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		s.mu.Unlock()
		return "", err
	}
	code := fmt.Sprintf("%0*d", codeDigits, number.Int64())
	s.challenges[id] = &challenge{app: app, email: address, linkHash: linkHash, digest: s.digest(id, app, address, code), expires: s.Now().Add(s.Settings.CodeTTL)}
	s.mu.Unlock()
	message := emailauth.Message{Email: address, Code: code, ExpiresInSeconds: int(s.Settings.CodeTTL / time.Second), Controller: site, DeviceName: "Sign in to " + s.displayName(app), Purpose: emailauth.PurposeAppAccess, App: app}
	if err := s.Sender.Send(ctx, message); err != nil {
		s.mu.Lock()
		delete(s.challenges, id)
		s.mu.Unlock()
	}
	return id, nil
}

// reserveRecipient bounds mail to one inbox and replaces its older pending code.
func (s *Service) reserveRecipient(key string) bool {
	now := s.Now()
	rate := s.recipients[key]
	if now.Sub(rate.start) >= time.Hour {
		rate = budget{start: now}
	}
	if rate.count >= 5 || now.Sub(rate.last) < 30*time.Second {
		return false
	}
	rate.count++
	rate.last = now
	s.recipients[key] = rate
	for id, entry := range s.challenges {
		if entry.app+"\x00"+entry.email == key || !now.Before(entry.expires) {
			delete(s.challenges, id)
		}
	}
	return true
}

// Verify consumes a code. A link-started challenge also consumes its link, so the link is single-use.
func (s *Service) Verify(app, id, code string) (string, error) {
	return s.verifyWithKey(app, id, code, "")
}

func (s *Service) verifyWithKey(app, id, code, clientKey string) (string, error) {
	invalid := errors.New("invalid or expired code")
	bucketKey := app + "\x00id:" + id
	if clientKey != "" {
		bucketKey = app + "\x00ip:" + clientKey
	}
	s.mu.Lock()
	if !s.takePartitioned(&s.guessBuckets, bucketKey, time.Minute, 60) || !s.take(&s.guesses, time.Minute, 1200) {
		s.mu.Unlock()
		return "", errThrottled
	}
	entry := s.challenges[id]
	if entry == nil || entry.app != app {
		s.mu.Unlock()
		return "", invalid
	}
	entry.attempts++
	expired := !s.Now().Before(entry.expires) || entry.attempts > s.Settings.CodeAttempts
	valid := !expired && hmac.Equal(entry.digest, s.digest(id, app, entry.email, strings.TrimSpace(code)))
	if valid || expired || entry.attempts >= s.Settings.CodeAttempts {
		delete(s.challenges, id)
	}
	s.mu.Unlock()
	if !valid {
		return "", invalid
	}
	if entry.linkHash != "" {
		linkApp, linkEmail, err := s.Store.ConsumeAppAccessLink(entry.linkHash, s.Now())
		if err != nil || linkApp != app || linkEmail != entry.email {
			return "", invalid
		}
	}
	invited, err := s.Store.AppAccessInvited(app, entry.email)
	if err != nil || !invited {
		return "", invalid
	}
	return entry.email, nil
}

// Configure applies controller-wide settings; a nil sender keeps the current one.
func (s *Service) Configure(settings Settings) {
	if settings.Sender != nil {
		s.Sender = settings.Sender
	}
	settings.Sender = nil
	s.Settings = settings
}

// displayName shows the operator's product name alongside the app when branding is configured.
func (s *Service) displayName(app string) string {
	if s.Settings.ProductName == "" {
		return app
	}
	return app + " (" + s.Settings.ProductName + ")"
}
