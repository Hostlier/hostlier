package controller

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/textproto"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/http2"
	"hostlier/internal/model"
)

const (
	relayHeaderPrefix       = "X-Hostlier-Relay-"
	relayUpgradeHeader      = "X-Hostlier-Relay-Upgrade"
	relayUpgradedHeader     = "X-Hostlier-Relay-Upgraded"
	relayOriginMethodHeader = "X-Hostlier-Relay-Origin-Method"
)

var relayWSDrainTimeoutNs atomic.Int64

func init() {
	relayWSDrainTimeoutNs.Store(int64(10 * time.Second))
}

// isRelayHost reports whether host belongs to a master-leased relay hostname that must never reach management APIs or gRPC.
func (c *Controller) isRelayHost(raw string) bool {
	host := canonicalHost(raw)
	if host == "" {
		return false
	}
	c.mu.Lock()
	_, exists := c.state.RelayLeases[host]
	c.mu.Unlock()
	return exists
}

// serveRelay isolates master-leased public hostnames from management routes
// and forwards requests over the target worker's dedicated reverse HTTP/2 pool.
func (c *Controller) serveRelay(w http.ResponseWriter, r *http.Request, local bool) bool {
	if local {
		return false
	}
	host := canonicalHost(r.Host)
	if host == "" {
		return false
	}
	c.mu.Lock()
	lease, exists := c.state.RelayLeases[host]
	if !exists {
		c.mu.Unlock()
		return false
	}
	closed := c.closed
	var pool *ingressPool
	if !closed && lease.Status == relayLeaseActive && len(lease.Targets) > 0 {
		pool = c.relayPools[lease.Targets[0].Fingerprint]
	}
	c.mu.Unlock()

	if closed || lease.Status != relayLeaseActive || len(lease.Targets) == 0 {
		http.NotFound(w, r)
		return true
	}
	if pool == nil {
		http.Error(w, "Service unavailable", http.StatusServiceUnavailable)
		return true
	}
	// Relayed streams (SSE, WebSockets, streaming gRPC) outlive REST request deadlines.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})

	if isWebSocketUpgrade(r) {
		c.serveRelayWebSocket(w, r, host, pool)
		return true
	}
	c.serveRelayHTTP(w, r, host, pool)
	return true
}

func canonicalHost(raw string) string {
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return host
}

func isGRPCRequest(r *http.Request) bool {
	return strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/grpc")
}

func headerHasToken(h http.Header, key, token string) bool {
	for _, value := range h.Values(key) {
		for _, part := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

func isWebSocketUpgrade(r *http.Request) bool {
	return r.Method == http.MethodGet &&
		headerHasToken(r.Header, "Connection", "upgrade") &&
		strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") &&
		strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key")) != "" &&
		strings.TrimSpace(r.Header.Get("Sec-WebSocket-Version")) == "13"
}

func isInternalRelayHeader(k string) bool {
	return strings.HasPrefix(strings.ToLower(k), strings.ToLower(relayHeaderPrefix))
}

func stripRelayHeaders(h http.Header) {
	for k := range h {
		if isInternalRelayHeader(k) {
			h.Del(k)
		}
	}
}

func preservedForwardedFor(r *http.Request) string {
	existing := strings.TrimSpace(strings.Join(r.Header.Values("X-Forwarded-For"), ", "))
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		ip = r.RemoteAddr
	}
	// When fronted by local Caddy/Nginx, trust the edge's X-Forwarded-For instead of appending 127.0.0.1.
	if existing != "" {
		if parsed := net.ParseIP(ip); parsed != nil && parsed.IsLoopback() {
			return existing
		}
	}
	if ip == "" {
		return existing
	}
	if existing == "" {
		return ip
	}
	return existing + ", " + ip
}

func newRelayReverseProxy(transport http.RoundTripper, grpcReq bool, rewrite func(*httputil.ProxyRequest)) *httputil.ReverseProxy {
	flushInterval := time.Duration(-1)
	// Native HTTP/2 streaming handles gRPC without forcing premature empty DATA frames on trailers-only errors.
	if grpcReq {
		flushInterval = 0
	}
	return &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: flushInterval,
		Rewrite:       rewrite,
		ErrorHandler: func(rw http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(rw, "Bad gateway", http.StatusBadGateway)
		},
	}
}

func (c *Controller) serveRelayHTTP(w http.ResponseWriter, r *http.Request, host string, pool *ingressPool) {
	xff := preservedForwardedFor(r)
	proxy := newRelayReverseProxy(pool, isGRPCRequest(r), func(pr *httputil.ProxyRequest) {
		pr.SetURL(&url.URL{Scheme: "https", Host: "relay.invalid"})
		pr.Out.Host = pr.In.Host
		stripRelayHeaders(pr.Out.Header)
		if xff != "" {
			pr.Out.Header.Set("X-Forwarded-For", xff)
		}
		pr.Out.Header.Set("X-Forwarded-Proto", "https")
		pr.Out.Header.Set("X-Forwarded-Host", host)
	})
	proxy.ServeHTTP(w, r)
}

var hopByHopHeaders = map[string]bool{
	"Connection":          true,
	"Keep-Alive":          true,
	"Proxy-Authenticate":  true,
	"Proxy-Authorization": true,
	"Proxy-Connection":    true,
	"Te":                  true,
	"Trailer":             true,
	"Transfer-Encoding":   true,
	"Upgrade":             true,
}

func copyNonHopHeaders(dst, src http.Header) {
	connTokens := map[string]bool{}
	for _, v := range src.Values("Connection") {
		for _, tok := range strings.Split(v, ",") {
			if name := textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(tok)); name != "" {
				connTokens[name] = true
			}
		}
	}
	for k, vals := range src {
		canon := textproto.CanonicalMIMEHeaderKey(k)
		if hopByHopHeaders[canon] || connTokens[canon] || isInternalRelayHeader(k) {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

// copyRelayResponseHeaders copies response headers while stripping internal markers
// and optionally omitting framing headers synthesized during WebSocket 101 / H2 bridging.
func copyRelayResponseHeaders(dst, src http.Header, stripUpgradeFraming, skipDate bool) {
	for k, vals := range src {
		if isInternalRelayHeader(k) {
			continue
		}
		if stripUpgradeFraming {
			switch strings.ToLower(k) {
			case "upgrade", "connection", "content-length", "transfer-encoding":
				continue
			case "date":
				if skipDate {
					continue
				}
			}
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

// serveRelayWebSocket tunnels a WebSocket upgrade across a single bidirectional HTTP/2 stream.
func (c *Controller) serveRelayWebSocket(w http.ResponseWriter, r *http.Request, host string, pool *ingressPool) {
	cc, err := pool.pick()
	if err != nil {
		http.Error(w, "Service unavailable", http.StatusServiceUnavailable)
		return
	}
	pr, pw := io.Pipe()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	outURL := &url.URL{Scheme: "https", Host: "relay.invalid", Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}
	outReq, err := http.NewRequestWithContext(ctx, http.MethodPost, outURL.String(), pr)
	if err != nil {
		pr.Close()
		pw.Close()
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	outReq.Host = r.Host
	copyNonHopHeaders(outReq.Header, r.Header)
	if xff := preservedForwardedFor(r); xff != "" {
		outReq.Header.Set("X-Forwarded-For", xff)
	}
	outReq.Header.Set("X-Forwarded-Proto", "https")
	outReq.Header.Set("X-Forwarded-Host", host)
	outReq.Header.Set(relayUpgradeHeader, "websocket")
	outReq.Header.Set(relayOriginMethodHeader, r.Method)

	resp, err := cc.RoundTrip(outReq)
	if err != nil {
		pr.Close()
		pw.Close()
		http.Error(w, "Bad gateway", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK || resp.Header.Get(relayUpgradedHeader) != "1" {
		pw.Close()
		copyRelayResponseHeaders(w.Header(), resp.Header, false, false)
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
		return
	}
	spliceClientWebSocket(w, resp, pw, cancel)
}

func spliceClientWebSocket(w http.ResponseWriter, resp *http.Response, pw *io.PipeWriter, cancel context.CancelFunc) {
	rc := http.NewResponseController(w)
	clientConn, brw, err := rc.Hijack()
	if err != nil {
		pw.Close()
		cancel()
		http.Error(w, "WebSocket upgrade unsupported", http.StatusHTTPVersionNotSupported)
		return
	}
	defer clientConn.Close()

	cleanHeaders := http.Header{}
	copyRelayResponseHeaders(cleanHeaders, resp.Header, true, true)
	var head strings.Builder
	head.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n")
	_ = cleanHeaders.Write(&head)
	head.WriteString("\r\n")
	if _, err := brw.WriteString(head.String()); err != nil || brw.Flush() != nil {
		pw.Close()
		cancel()
		return
	}

	var drainMu sync.Mutex
	var drainTimer *time.Timer
	defer func() {
		drainMu.Lock()
		if drainTimer != nil {
			drainTimer.Stop()
		}
		drainMu.Unlock()
	}()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		defer func() {
			_ = pw.Close()
			drainMu.Lock()
			drainTimer = time.AfterFunc(time.Duration(relayWSDrainTimeoutNs.Load()), cancel)
			drainMu.Unlock()
		}()
		if n := brw.Reader.Buffered(); n > 0 {
			if _, err := io.CopyN(pw, brw.Reader, int64(n)); err != nil {
				cancel()
				return
			}
		}
		if _, err := io.Copy(pw, clientConn); err != nil {
			cancel()
		}
	}()
	go func() {
		defer wg.Done()
		defer func() {
			cancel()
			_ = clientConn.Close()
		}()
		_, _ = io.Copy(clientConn, resp.Body)
	}()
	wg.Wait()
}

// workerRelayLoopback resolves the worker's local loopback Caddy listener address.
func (c *Controller) workerRelayLoopback() string {
	if c.opts.RelayLoopback != "" {
		return c.opts.RelayLoopback
	}
	return model.DefaultRelayLoopback
}

// serveRelayIngress handles public requests arriving on the worker over the reverse HTTP/2 connection.
func (c *Controller) serveRelayIngress(w http.ResponseWriter, r *http.Request, peer *masterPeer) {
	c.mu.Lock()
	authorized := !c.closed && peer != nil && c.master.peer == peer
	c.mu.Unlock()
	if !authorized {
		http.Error(w, "Master peer revoked", http.StatusForbidden)
		return
	}
	target := c.workerRelayLoopback()
	if strings.EqualFold(r.Header.Get(relayUpgradeHeader), "websocket") {
		c.workerServeRelayWebSocket(w, r, target)
		return
	}
	c.workerServeRelayHTTP(w, r, target)
}

func (c *Controller) workerServeRelayHTTP(w http.ResponseWriter, r *http.Request, target string) {
	grpcReq := isGRPCRequest(r)
	var transport http.RoundTripper = c.workerRelayHTTPTransport()
	if grpcReq {
		transport = c.workerRelayH2CTransport()
	}
	proxy := newRelayReverseProxy(transport, grpcReq, func(pr *httputil.ProxyRequest) {
		pr.SetURL(&url.URL{Scheme: "http", Host: target})
		pr.Out.Host = pr.In.Host
		stripRelayHeaders(pr.Out.Header)
		// Preserve forwarding identity established by the master without appending master's IP.
		for _, key := range []string{"X-Forwarded-For", "X-Forwarded-Proto", "X-Forwarded-Host"} {
			if v := pr.In.Header.Get(key); v != "" {
				pr.Out.Header.Set(key, v)
			}
		}
	})
	proxy.ServeHTTP(w, r)
}

func (c *Controller) initWorkerRelayTransports() {
	c.relayTransportOnce.Do(func() {
		dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
		c.relayHTTPTransport = &http.Transport{
			DialContext:         dialer.DialContext,
			MaxIdleConns:        128,
			MaxIdleConnsPerHost: 64,
			IdleConnTimeout:     60 * time.Second,
		}
		c.relayH2CTransport = &http2.Transport{
			AllowHTTP: true,
			DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
				return dialer.DialContext(ctx, network, addr)
			},
			ReadIdleTimeout: 30 * time.Second,
			PingTimeout:     10 * time.Second,
		}
	})
}

func (c *Controller) workerRelayHTTPTransport() *http.Transport {
	c.initWorkerRelayTransports()
	return c.relayHTTPTransport
}

func (c *Controller) workerRelayH2CTransport() *http2.Transport {
	c.initWorkerRelayTransports()
	return c.relayH2CTransport
}

func (c *Controller) closeRelayTransports() {
	if c.relayHTTPTransport != nil {
		c.relayHTTPTransport.CloseIdleConnections()
	}
	if c.relayH2CTransport != nil {
		c.relayH2CTransport.CloseIdleConnections()
	}
}

// workerServeRelayWebSocket performs an HTTP/1.1 WebSocket upgrade against the worker's loopback edge
// and splices raw frames bidirectionally over the reverse HTTP/2 stream.
func (c *Controller) workerServeRelayWebSocket(w http.ResponseWriter, r *http.Request, target string) {
	dialCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	upConn, err := (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext(dialCtx, "tcp", target)
	cancel()
	if err != nil {
		http.Error(w, "Bad gateway", http.StatusBadGateway)
		return
	}
	defer upConn.Close()

	outURL := &url.URL{
		Scheme:   "http",
		Host:     target,
		Path:     r.URL.Path,
		RawPath:  r.URL.RawPath,
		RawQuery: r.URL.RawQuery,
	}
	outReq, err := http.NewRequest(http.MethodGet, outURL.String(), nil)
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	outReq.Host = r.Host
	copyNonHopHeaders(outReq.Header, r.Header)
	outReq.Header.Set("Connection", "Upgrade")
	outReq.Header.Set("Upgrade", "websocket")
	if err := outReq.Write(upConn); err != nil {
		http.Error(w, "Bad gateway", http.StatusBadGateway)
		return
	}

	br := bufio.NewReader(upConn)
	upResp, err := http.ReadResponse(br, outReq)
	if err != nil {
		http.Error(w, "Bad gateway", http.StatusBadGateway)
		return
	}
	defer upResp.Body.Close()

	if upResp.StatusCode != http.StatusSwitchingProtocols {
		copyRelayResponseHeaders(w.Header(), upResp.Header, false, false)
		w.WriteHeader(upResp.StatusCode)
		_, _ = io.Copy(w, upResp.Body)
		return
	}

	copyRelayResponseHeaders(w.Header(), upResp.Header, true, false)
	w.Header().Set(relayUpgradedHeader, "1")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	_ = rc.Flush()

	spliceWorkerWebSocket(w, r, rc, upConn, br)
}

func spliceWorkerWebSocket(w io.Writer, r *http.Request, rc *http.ResponseController, upConn net.Conn, br *bufio.Reader) {
	stop := context.AfterFunc(r.Context(), func() { _ = upConn.Close() })
	defer stop()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(upConn, r.Body)
		if tcp, ok := upConn.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		buf := make([]byte, 32*1024)
		for {
			n, readErr := br.Read(buf)
			if n > 0 {
				if _, writeErr := w.Write(buf[:n]); writeErr != nil {
					_ = upConn.Close()
					return
				}
				_ = rc.Flush()
			}
			if readErr != nil {
				return
			}
		}
	}()
	wg.Wait()
}
