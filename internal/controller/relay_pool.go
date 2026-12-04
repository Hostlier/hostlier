package controller

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/http2"
	"hostlier/internal/fleet"
	"hostlier/internal/model"
)

const (
	relayPoolSize     = 4
	relayMaxPerWorker = 8
)

type notifyCloseConn struct {
	net.Conn
	mu        sync.Mutex
	closed    bool
	callbacks []func()
}

func (n *notifyCloseConn) onClose(fn func()) {
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		fn()
		return
	}
	n.callbacks = append(n.callbacks, fn)
	n.mu.Unlock()
}

func (n *notifyCloseConn) Close() error {
	err := n.Conn.Close()
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return err
	}
	n.closed = true
	cbs := n.callbacks
	n.callbacks = nil
	n.mu.Unlock()
	for _, fn := range cbs {
		fn()
	}
	return err
}

type ingressEntry struct {
	conn *http2.ClientConn
	raw  *notifyCloseConn
}

type ingressPool struct {
	mu    sync.Mutex
	conns []*ingressEntry
	next  atomic.Uint64
}

func (p *ingressPool) add(entry *ingressEntry) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pruneLocked()
	if len(p.conns) >= relayMaxPerWorker {
		return false
	}
	p.conns = append(p.conns, entry)
	return true
}

func (p *ingressPool) remove(entry *ingressEntry) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, existing := range p.conns {
		if existing == entry {
			p.conns = append(p.conns[:i], p.conns[i+1:]...)
			return
		}
	}
}

func (p *ingressPool) pruneLocked() {
	live := p.conns[:0]
	for _, entry := range p.conns {
		if entry.conn.CanTakeNewRequest() {
			live = append(live, entry)
		}
	}
	p.conns = live
}

func (p *ingressPool) pick() (*http2.ClientConn, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pruneLocked()
	if len(p.conns) == 0 {
		return nil, model.Err("HOST_UNAVAILABLE", "No active ingress connection to worker")
	}
	idx := p.next.Add(1) % uint64(len(p.conns))
	return p.conns[idx].conn, nil
}

func (p *ingressPool) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pruneLocked()
	return len(p.conns)
}

func (p *ingressPool) closeAll() {
	p.mu.Lock()
	entries := append([]*ingressEntry(nil), p.conns...)
	p.conns = nil
	p.mu.Unlock()
	for _, entry := range entries {
		_ = entry.conn.Close()
		_ = entry.raw.Close()
	}
}

// RoundTrip selects a healthy reverse HTTP/2 connection from this worker's pool.
func (p *ingressPool) RoundTrip(req *http.Request) (*http.Response, error) {
	cc, err := p.pick()
	if err != nil {
		return nil, err
	}
	return cc.RoundTrip(req)
}

// acceptIngressConn registers a worker-initiated reverse HTTP/2 connection on the master.
func (c *Controller) acceptIngressConn(pin string, raw *tls.Conn) {
	c.mu.Lock()
	if c.closed || !c.enrolledPin(pin) {
		c.mu.Unlock()
		raw.Close()
		return
	}
	if c.relayPools == nil {
		c.relayPools = make(map[string]*ingressPool)
	}
	pool := c.relayPools[pin]
	if pool == nil {
		pool = &ingressPool{}
		c.relayPools[pin] = pool
	}
	c.mu.Unlock()

	wrapped := &notifyCloseConn{Conn: raw}
	transport := &http2.Transport{
		ReadIdleTimeout: 30 * time.Second,
		PingTimeout:     10 * time.Second,
	}
	cc, err := transport.NewClientConn(wrapped)
	if err != nil {
		wrapped.Close()
		return
	}
	entry := &ingressEntry{conn: cc, raw: wrapped}

	c.mu.Lock()
	if c.closed || !c.enrolledPin(pin) {
		c.mu.Unlock()
		_ = cc.Close()
		_ = wrapped.Close()
		return
	}
	added := pool.add(entry)
	c.mu.Unlock()
	if !added {
		_ = cc.Close()
		_ = wrapped.Close()
		return
	}
	stop := context.AfterFunc(c.ctx, func() {
		_ = cc.Close()
		_ = wrapped.Close()
	})
	wrapped.onClose(func() {
		stop()
		pool.remove(entry)
	})
}

// closeRelayPool tears down all reverse ingress connections for a revoked worker identity.
// Caller holds c.mu.
func (c *Controller) closeRelayPool(pin string) {
	if pool := c.relayPools[pin]; pool != nil {
		delete(c.relayPools, pin)
		pool.closeAll()
	}
}

// closeAllRelayPools drains every worker ingress pool during controller shutdown.
func (c *Controller) closeAllRelayPools() {
	c.mu.Lock()
	pools := make([]*ingressPool, 0, len(c.relayPools))
	for pin, pool := range c.relayPools {
		pools = append(pools, pool)
		delete(c.relayPools, pin)
	}
	c.mu.Unlock()
	for _, pool := range pools {
		pool.closeAll()
	}
}

// relayPoolFor returns the live reverse ingress pool for a worker pin.
func (c *Controller) relayPoolFor(pin string) *ingressPool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	return c.relayPools[pin]
}

// relayConnections reports how many active reverse ingress connections a worker currently holds.
func (c *Controller) relayConnections(pin string) int {
	pool := c.relayPoolFor(pin)
	if pool == nil {
		return 0
	}
	return pool.count()
}

// startMasterIngress launches the bounded pool of worker-to-master reverse HTTP/2 connections.
func (c *Controller) startMasterIngress(peer *masterPeer, identity fleet.Identity, endpoint string) {
	for slot := range relayPoolSize {
		c.wg.Add(1)
		go c.connectMasterIngress(peer, identity, endpoint, slot)
	}
}

// connectMasterIngress maintains one outbound reverse HTTP/2 connection with bounded backoff.
func (c *Controller) connectMasterIngress(peer *masterPeer, identity fleet.Identity, endpoint string, slot int) {
	defer c.wg.Done()
	runPeerLoop(peer.ctx, time.Duration(slot)*150*time.Millisecond, func() {
		c.runMasterIngress(peer, identity, endpoint)
	})
}

func ingressDialAddress(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" {
		return "", model.Err("INVALID_HOST", "Invalid master fleet URL")
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return net.JoinHostPort(u.Hostname(), port), nil
}

// runMasterIngress dials the master over pinned mTLS with ALPN hostlier-ingress
// and serves an HTTP/2 server directly on that connection.
func (c *Controller) runMasterIngress(peer *masterPeer, identity fleet.Identity, endpoint string) {
	addr, err := ingressDialAddress(endpoint)
	if err != nil {
		return
	}
	cfg, err := fleet.IngressClientTLS(identity, peer.pin)
	if err != nil {
		return
	}
	dialCtx, cancel := context.WithTimeout(peer.ctx, 10*time.Second)
	raw, err := (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext(dialCtx, "tcp", addr)
	cancel()
	if err != nil {
		return
	}
	tlsConn := tls.Client(raw, cfg)
	hsCtx, hsCancel := context.WithTimeout(peer.ctx, 10*time.Second)
	err = tlsConn.HandshakeContext(hsCtx)
	hsCancel()
	if err != nil {
		tlsConn.Close()
		return
	}
	if tlsConn.ConnectionState().NegotiatedProtocol != fleet.IngressALPN {
		tlsConn.Close()
		return
	}
	stop := context.AfterFunc(peer.ctx, func() { _ = tlsConn.Close() })
	defer func() {
		stop()
		_ = tlsConn.Close()
	}()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.serveRelayIngress(w, r, peer)
	})
	server := &http2.Server{
		MaxConcurrentStreams: 256,
		ReadIdleTimeout:      30 * time.Second,
		PingTimeout:          10 * time.Second,
	}
	server.ServeConn(tlsConn, &http2.ServeConnOpts{Context: peer.ctx, Handler: handler})
}
