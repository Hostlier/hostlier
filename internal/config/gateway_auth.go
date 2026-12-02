package config

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"strings"

	"hostlier/internal/model"
)

// MatchRoutePrefix matches reqPath against routePath on an exact segment boundary and returns the relative suffix.
func MatchRoutePrefix(reqPath, routePath string) (string, bool) {
	// Normalize empty request paths to root before prefix checks.
	if reqPath == "" {
		reqPath = "/"
	}
	// Root routes match every request path on the host.
	if routePath == "" || routePath == "/" {
		return reqPath, true
	}
	// Match the exact prefix itself as the mounted root.
	if reqPath == routePath {
		return "/", true
	}
	// Require a slash boundary so /fn does not match /fn-other.
	if strings.HasPrefix(reqPath, routePath+"/") {
		return reqPath[len(routePath):], true
	}
	return "", false
}

// VerifyBearerHeader compares an Authorization Bearer token against secret in constant time.
func VerifyBearerHeader(header, secret string) bool {
	// Fail closed when either the secret or Authorization header is empty.
	if secret == "" {
		return false
	}
	fields := strings.Fields(strings.TrimSpace(header))
	// Require the exact two-token "Bearer <token>" structure (case-insensitive scheme).
	if len(fields) != 2 || !strings.EqualFold(fields[0], "bearer") {
		return false
	}
	a := sha256.Sum256([]byte(fields[1]))
	b := sha256.Sum256([]byte(secret))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

// DecodeHMACSignature parses either "sha256=<hex>" (case-insensitive prefix) or raw 64-char hex into a 32-byte digest.
func DecodeHMACSignature(raw string) ([]byte, bool) {
	trimmed := strings.TrimSpace(raw)
	// Strip the conventional sha256= prefix when supplied by webhook providers.
	if strings.HasPrefix(strings.ToLower(trimmed), "sha256=") {
		trimmed = trimmed[len("sha256="):]
	}
	decoded, err := hex.DecodeString(trimmed)
	return decoded, err == nil && len(decoded) == sha256.Size
}

// VerifyHMACHeader checks a request header's HMAC-SHA256 digest over body in constant time.
func VerifyHMACHeader(header, secret string, body []byte) bool {
	// Fail closed when the signing secret is unavailable.
	if secret == "" {
		return false
	}
	provided, ok := DecodeHMACSignature(header)
	// Reject missing or malformed signature headers before computing HMAC.
	if !ok {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(provided, mac.Sum(nil))
}

// normalizeOptionalProjectSchedule validates an optional top-level cron schedule and timezone on workflows or functions.
func normalizeOptionalProjectSchedule(p *model.Project) error {
	// Omitting schedule leaves the workload purely externally or API triggered.
	if p.Schedule == "" {
		// Reject a stray timezone when no schedule is declared.
		if p.TimeZone != "" {
			return invalid("timeZone requires schedule")
		}
		return nil
	}
	schedule, err := normalizeCronSchedule(model.CronSchedule{Schedule: p.Schedule, TimeZone: p.TimeZone})
	// Propagate cron syntax or timezone errors verbatim.
	if err != nil {
		return err
	}
	p.Schedule, p.TimeZone = schedule.Schedule, schedule.TimeZone
	return nil
}

// normalizeSecretAuthFields validates bearer/hmac secret references and optional HMAC signature headers.
func normalizeSecretAuthFields(mode, secret, header string) (string, string, error) {
	secretName := strings.TrimPrefix(strings.TrimSpace(secret), "secret://")
	// Require a valid Hostlier secret name rather than an inline plaintext credential.
	if !secretRE.MatchString(secretName) {
		return "", "", invalid("auth.mode " + mode + " requires a valid secret reference")
	}
	hdr := strings.TrimSpace(header)
	// Bearer mode always reads Authorization and rejects custom signature headers.
	if mode == "bearer" {
		// Reject custom header overrides on bearer auth to avoid ambiguous verification.
		if hdr != "" {
			return "", "", invalid("auth.mode bearer does not accept a custom header")
		}
		return secretName, "", nil
	}
	// Default HMAC header to Hostlier's standard SHA-256 webhook signature header.
	if hdr == "" {
		hdr = model.DefaultFunctionHMACHeader
	}
	// Require a valid RFC-compatible HTTP header token.
	if len(hdr) > 128 || !httpHeaderRE.MatchString(hdr) {
		return "", "", invalid("auth.header must be a valid HTTP header name")
	}
	return secretName, hdr, nil
}
