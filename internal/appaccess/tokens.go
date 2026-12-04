package appaccess

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hostlier/internal/store"
)

const (
	TokenPrefix = "hla_"
	// TokenHeader carries an access token when Authorization already belongs to the app,
	// for example a function with auth.mode: bearer. gRPC clients send it as metadata.
	TokenHeader       = "Hostlier-Access-Token"
	DefaultTokenTTL   = 30 * 24 * time.Hour
	MaxTokenTTL       = 365 * 24 * time.Hour
	minTokenTTL       = time.Hour
	maxTokenNameBytes = 64
	tokenTouchEvery   = time.Minute
	internalPrefix    = "hli_"
	internalTTL       = 5 * time.Minute
)

// ErrTokenNotAllowed is returned when an invitee without token permission asks for one.
var ErrTokenNotAllowed = errors.New("this invite does not allow access tokens")

// TokenStore is the token subset of the controller store.
type TokenStore interface {
	CreateAppAccessToken(store.AccessToken) error
	AppAccessTokenByHash(hash string) (store.AccessToken, error)
	TouchAppAccessToken(id string, now time.Time) error
	AppAccessTokens(app, email string) ([]store.AccessToken, error)
	RevokeAppAccessToken(app, email, id string) (bool, error)
	AppAccessTokenPermission(app, email string) (bool, error)
}

// ParseTokenTTL accepts Go durations plus whole days ("30d"); "never" returns 0 for a non-expiring token.
func ParseTokenTTL(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(strings.ToLower(raw))
	if raw == "" {
		return DefaultTokenTTL, nil
	}
	if raw == "never" {
		return 0, nil
	}
	invalid := errors.New("token ttl must be between 1h and 365d, or never")
	var ttl time.Duration
	if days, ok := strings.CutSuffix(raw, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n <= 0 || n > 365 {
			return 0, invalid
		}
		ttl = time.Duration(n) * 24 * time.Hour
	} else {
		parsed, err := time.ParseDuration(raw)
		if err != nil {
			return 0, invalid
		}
		ttl = parsed
	}
	if ttl < minTokenTTL || ttl > MaxTokenTTL {
		return 0, invalid
	}
	return ttl, nil
}

// HashAccessToken is the stored identity of an access token; separate domain from invite links.
func HashAccessToken(token string) string {
	sum := sha256.Sum256([]byte("hostlier-app-access-token-v1\x00" + token))
	return hex.EncodeToString(sum[:])
}

func (s *Service) tokens() (TokenStore, bool) {
	t, ok := s.Store.(TokenStore)
	return t, ok
}

// IssueToken mints a token bound to an invited address. ttl 0 means it never expires.
// The secret is returned once and never stored.
func (s *Service) IssueToken(app, email, name string, ttl time.Duration, createdBy string) (string, store.AccessToken, error) {
	ts, ok := s.tokens()
	if !ok {
		return "", store.AccessToken{}, errors.New("access tokens are unavailable")
	}
	name = strings.TrimSpace(name)
	if len(name) > maxTokenNameBytes || strings.ContainsAny(name, "\r\n\t") {
		return "", store.AccessToken{}, errors.New("token name must be at most 64 characters on one line")
	}
	if ttl != 0 && (ttl < minTokenTTL || ttl > MaxTokenTTL) {
		return "", store.AccessToken{}, errors.New("token ttl must be between 1h and 365d, or never")
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", store.AccessToken{}, err
	}
	secret := TokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	now := s.Now()
	record := store.AccessToken{ID: "tok_" + randomID()[:16], Hash: HashAccessToken(secret), App: app, Email: email, Name: name, CreatedAt: now.UnixMilli(), CreatedBy: createdBy}
	if ttl > 0 {
		record.ExpiresAt = now.Add(ttl).UnixMilli()
	}
	if err := ts.CreateAppAccessToken(record); err != nil {
		return "", store.AccessToken{}, err
	}
	record.Hash = ""
	return secret, record, nil
}

// VerifyToken returns the invitee bound to a valid, unexpired token for this app.
func (s *Service) VerifyToken(app, token string) (string, bool) {
	ts, ok := s.tokens()
	if !ok || app == "" || !strings.HasPrefix(token, TokenPrefix) || len(token) > 128 {
		return "", false
	}
	hash := HashAccessToken(token)
	record, err := ts.AppAccessTokenByHash(hash)
	if err != nil || !hmac.Equal([]byte(record.Hash), []byte(hash)) || record.App != app {
		return "", false
	}
	now := s.Now()
	if record.ExpiresAt != 0 && now.UnixMilli() >= record.ExpiresAt {
		return "", false
	}
	if now.UnixMilli()-record.LastUsedAt >= tokenTouchEvery.Milliseconds() {
		_ = ts.TouchAppAccessToken(record.ID, now)
	}
	return record.Email, true
}

// CanMintTokens reports whether an invitee may manage personal tokens from the sign-in pages.
func (s *Service) CanMintTokens(app, email string) bool {
	ts, ok := s.tokens()
	if !ok {
		return false
	}
	allowed, err := ts.AppAccessTokenPermission(app, email)
	return err == nil && allowed
}

// presentedToken reads an access token from the dedicated header or an hla_ bearer credential.
// Bearer values without the prefix belong to the app (function auth, controller credentials) and are ignored.
func presentedToken(r *http.Request) string {
	if value := strings.TrimSpace(r.Header.Get(TokenHeader)); value != "" {
		return value
	}
	scheme, value, ok := strings.Cut(strings.TrimSpace(r.Header.Get("Authorization")), " ")
	if ok && strings.EqualFold(scheme, "Bearer") && strings.HasPrefix(strings.TrimSpace(value), TokenPrefix) {
		return strings.TrimSpace(value)
	}
	return ""
}

// InternalCredential lets controller-originated requests (scheduled function triggers) pass an app's
// access check without an invitee. It is short-lived and bound to one app.
func (s *Service) InternalCredential(app string) string {
	expires := strconv.FormatInt(s.Now().Add(internalTTL).Unix(), 10)
	return internalPrefix + expires + "." + base64.RawURLEncoding.EncodeToString(s.internalMAC(app, expires))
}

func (s *Service) internalMAC(app, expires string) []byte {
	mac := hmac.New(sha256.New, s.sessionKey)
	mac.Write([]byte("hostlier-app-internal-v1\x00" + app + "\x00" + expires))
	return mac.Sum(nil)
}

func (s *Service) verifyInternal(app, value string) bool {
	body, ok := strings.CutPrefix(value, internalPrefix)
	if !ok {
		return false
	}
	expires, signature, ok := strings.Cut(body, ".")
	if !ok {
		return false
	}
	unix, err := strconv.ParseInt(expires, 10, 64)
	if err != nil || !s.Now().Before(time.Unix(unix, 0)) {
		return false
	}
	mac, err := base64.RawURLEncoding.DecodeString(signature)
	return err == nil && hmac.Equal(mac, s.internalMAC(app, expires))
}

// AllowedRequest runs the edge decision for a request the controller serves itself,
// so the workflow API gate matches what the edge enforces.
func (s *Service) AllowedRequest(r *http.Request, app, host, base string) bool {
	cookie := ""
	if c, err := r.Cookie(CookieName(app)); err == nil {
		cookie = c.Value
	}
	return s.Decide(app, host, base, cookie, presentedToken(r))
}
