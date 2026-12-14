// Package engineoauth implements Hostlier's confidential management connection to Fused.
package engineoauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Metadata contains issuer-bound endpoints, never caller-selected token destinations.
type Metadata struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	RevocationEndpoint    string `json:"revocation_endpoint"`
}

// Tokens are private controller credentials, never deployment environment variables.
type Tokens struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
}

// Client rejects redirects and blocks SSRF to private, link-local, metadata, or DNS-rebound loopback addresses.
func Client() *http.Client {
	return clientForTarget(false)
}

func clientForTarget(allowLiteralLoopback bool) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, errors.New("invalid Engine address")
			}
			// If a literal IP is dialed, allow loopback only when explicitly permitted for literal-loopback dev/test origins.
			if literal := net.ParseIP(host); literal != nil {
				if !allowedEngineIP(literal, allowLiteralLoopback) {
					return nil, errors.New("Engine destination address is not publicly routable")
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort(literal.String(), port))
			}
			// Hostnames must never resolve to loopback, private, link-local, or unspecified addresses (blocks DNS rebinding).
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil || len(ips) == 0 {
				return nil, errors.New("Engine address resolution failed")
			}
			for _, ipAddr := range ips {
				if !allowedEngineIP(ipAddr.IP, false) {
					return nil, errors.New("Engine destination address is not publicly routable")
				}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
		},
	}
	// Reject redirects even when the destination appears related to Engine.
	return &http.Client{
		Transport: transport,
		Timeout:   15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("Engine redirects are not allowed")
		},
	}
}

func allowedEngineIP(ip net.IP, allowLoopback bool) bool {
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLoopback() {
		return allowLoopback
	}
	if ip.IsUnspecified() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		// Reject 0.0.0.0/8 (this network), 100.64.0.0/10 (CGNAT / Tailscale), and 192.0.0.0/24, 198.18.0.0/15, 240.0.0.0/4.
		if v4[0] == 0 || (v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127) || (v4[0] == 198 && (v4[1] == 18 || v4[1] == 19)) || v4[0] >= 240 {
			return false
		}
	}
	return true
}

// Origin permits HTTPS (blocking non-public IPs) and literal loopback HTTP for local development only.
func Origin(raw string) (string, error) {
	u, err := url.Parse(raw)
	// Reject ambiguous authorities and URLs carrying credentials or query data.
	if err != nil || !validOrigin(u) {
		return "", errors.New("Engine URL must be an HTTPS origin")
	}
	ip := net.ParseIP(u.Hostname())
	// Remote engines must authenticate their TLS endpoint.
	if u.Scheme != "https" && !(u.Scheme == "http" && ip != nil && ip.IsLoopback()) {
		return "", errors.New("Engine requires HTTPS")
	}
	if ip != nil && !allowedEngineIP(ip, true) {
		return "", errors.New("Engine destination address is not publicly routable")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// Discover validates every endpoint before any private material is sent.
func Discover(ctx context.Context, origin string) (Metadata, error) {
	var m Metadata
	origin, err := Origin(origin)
	// Invalid origins cannot trigger network access.
	if err != nil {
		return m, err
	}
	err = Request(ctx, "GET", origin+"/.well-known/oauth-authorization-server", "", "", nil, &m)
	// Discovery must identify the exact selected issuer.
	if err != nil {
		return m, err
	}
	// A discovery document cannot substitute another issuer.
	if m.Issuer != origin {
		return m, errors.New("OAuth issuer mismatch")
	}
	// All back channels are pinned to the selected origin.
	for _, e := range []string{m.AuthorizationEndpoint, m.TokenEndpoint, m.RevocationEndpoint} {
		u, parseErr := url.Parse(e)
		// Reject invalid protocol state before advancing the connection.
		if parseErr != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme+"://"+u.Host != origin {
			return m, errors.New("OAuth endpoint outside selected Engine")
		}
	}
	return m, nil
}

// Request bounds responses and emits only status codes on upstream failures.
func Request(ctx context.Context, method, endpoint, bearer, contentType string, body io.Reader, result any) error {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	// Reject malformed URLs before adding authorization.
	if err != nil {
		return errors.New("invalid Engine request")
	}
	// Attach management authority only to authenticated Engine operations.
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	// Set the explicit protocol encoding for request bodies.
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	allowLoopback := false
	if req.URL != nil {
		if ip := net.ParseIP(req.URL.Hostname()); ip != nil && ip.IsLoopback() {
			allowLoopback = true
		}
	}
	response, err := clientForTarget(allowLoopback).Do(req)
	// Transport errors may contain private callback URLs, so keep them out of API errors.
	if err != nil {
		return errors.New("Engine request failed")
	}
	defer response.Body.Close()
	// Report only the upstream status, never its potentially secret response body.
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("Engine returned HTTP %d", response.StatusCode)
	}
	// Bodyless success needs no response decoding.
	if result == nil {
		return nil
	}
	if err = json.NewDecoder(io.LimitReader(response.Body, 65536)).Decode(result); err != nil {
		return errors.New("invalid Engine response")
	}
	return nil
}

// Exchange performs code redemption or refresh and validates usable bearer tokens.
func Exchange(ctx context.Context, endpoint string, form url.Values) (Tokens, error) {
	var t Tokens
	err := Request(ctx, "POST", endpoint, "", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()), &t)
	// Missing or invalid token fields cannot become an authenticated connection.
	if err != nil {
		return t, err
	}
	// Reject invalid protocol state before advancing the connection.
	if t.AccessToken == "" || !strings.EqualFold(t.TokenType, "Bearer") || t.ExpiresIn <= 0 {
		return Tokens{}, errors.New("invalid OAuth token response")
	}
	return t, nil
}

// validOrigin rejects paths and ambient credentials before transport policy is evaluated.
func validOrigin(u *url.URL) bool {
	return u.Hostname() != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && (u.Path == "" || u.Path == "/")
}
