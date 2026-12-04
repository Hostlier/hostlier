package controller

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"net"
	"sync"
	"time"

	"hostlier/internal/fleet"
)

// fleetMuxListener splits one pinned mTLS fleet port by ALPN so management gRPC ("h2")
// and public app ingress ("hostlier-ingress") never share HTTP servers or timeouts.
type fleetMuxListener struct {
	ctx       context.Context
	raw       net.Listener
	tlsConfig *tls.Config
	onIngress func(pin string, conn *tls.Conn)
	h2Ch      chan net.Conn
	done      chan struct{}
	closeOnce sync.Once
	sem       chan struct{}
	mu        sync.Mutex
	activeH2  map[*tls.Conn]struct{}
}

func newFleetMuxListener(ctx context.Context, raw net.Listener, cfg *tls.Config, onIngress func(string, *tls.Conn)) *fleetMuxListener {
	m := &fleetMuxListener{
		ctx:       ctx,
		raw:       raw,
		tlsConfig: cfg,
		onIngress: onIngress,
		h2Ch:      make(chan net.Conn, 64),
		done:      make(chan struct{}),
		sem:       make(chan struct{}, 64),
		activeH2:  make(map[*tls.Conn]struct{}),
	}
	go m.acceptLoop()
	return m
}

func (m *fleetMuxListener) acceptLoop() {
	defer m.Close()
	for {
		conn, err := m.raw.Accept()
		if err != nil {
			if m.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			select {
			case <-m.done:
				return
			case <-time.After(10 * time.Millisecond):
				continue
			}
		}
		select {
		case m.sem <- struct{}{}:
			go m.handshake(conn)
		case <-m.done:
			conn.Close()
			return
		default:
			// Shed excess concurrent TLS handshakes rather than growing unbounded goroutines.
			conn.Close()
		}
	}
}

func (m *fleetMuxListener) handshake(raw net.Conn) {
	defer func() { <-m.sem }()
	wrapped := &notifyCloseConn{Conn: raw}
	tlsConn := tls.Server(wrapped, m.tlsConfig)
	hsCtx, cancel := context.WithTimeout(m.ctx, 10*time.Second)
	err := tlsConn.HandshakeContext(hsCtx)
	cancel()
	if err != nil {
		tlsConn.Close()
		return
	}
	state := tlsConn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		tlsConn.Close()
		return
	}
	switch state.NegotiatedProtocol {
	case fleet.IngressALPN:
		if m.onIngress == nil {
			tlsConn.Close()
			return
		}
		sum := sha256.Sum256(state.PeerCertificates[0].Raw)
		pin := hex.EncodeToString(sum[:])
		go m.onIngress(pin, tlsConn)
	case "h2":
		m.mu.Lock()
		select {
		case <-m.done:
			m.mu.Unlock()
			tlsConn.Close()
			return
		default:
			m.activeH2[tlsConn] = struct{}{}
		}
		m.mu.Unlock()
		wrapped.onClose(func() {
			m.mu.Lock()
			delete(m.activeH2, tlsConn)
			m.mu.Unlock()
		})
		select {
		case m.h2Ch <- tlsConn:
		case <-m.done:
			tlsConn.Close()
		}
	default:
		tlsConn.Close()
	}
}

func (m *fleetMuxListener) Accept() (net.Conn, error) {
	select {
	case conn := <-m.h2Ch:
		return conn, nil
	case <-m.done:
		return nil, net.ErrClosed
	}
}

func (m *fleetMuxListener) Close() error {
	var err error
	m.closeOnce.Do(func() {
		close(m.done)
		err = m.raw.Close()
		for {
			select {
			case conn := <-m.h2Ch:
				conn.Close()
			default:
				m.mu.Lock()
				conns := make([]*tls.Conn, 0, len(m.activeH2))
				for c := range m.activeH2 {
					conns = append(conns, c)
				}
				m.mu.Unlock()
				for _, c := range conns {
					_ = c.Close()
				}
				return
			}
		}
	})
	return err
}

func (m *fleetMuxListener) Addr() net.Addr { return m.raw.Addr() }
