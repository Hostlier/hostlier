package fleet

import (
	"crypto/tls"
	"net"
	"testing"
)

func TestFleetTLSNegotiatesPostQuantumHybridKEM(t *testing.T) {
	serverID, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	clientID, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	serverPin, err := Fingerprint(serverID.Certificate)
	if err != nil {
		t.Fatal(err)
	}
	clientPin, err := Fingerprint(clientID.Certificate)
	if err != nil {
		t.Fatal(err)
	}

	serverCfg, err := ServerTLS(serverID, func(pin string) bool { return pin == clientPin })
	if err != nil {
		t.Fatal(err)
	}
	clientCfg, err := TLS(clientID, serverPin, false)
	if err != nil {
		t.Fatal(err)
	}

	ln, err := tls.Listen("tcp", "127.0.0.1:0", serverCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	done := make(chan error, 1)
	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			done <- acceptErr
			return
		}
		defer conn.Close()
		done <- conn.(*tls.Conn).Handshake()
	}()

	conn, err := tls.Dial("tcp", ln.Addr().String(), clientCfg)
	if err != nil {
		t.Fatalf("PQ fleet TLS dial failed: %v", err)
	}
	defer conn.Close()
	state := conn.ConnectionState()
	if state.Version != tls.VersionTLS13 {
		t.Fatalf("expected TLS 1.3, got %x", state.Version)
	}
	if state.CurveID != tls.SecP384r1MLKEM1024 && state.CurveID != tls.X25519MLKEM768 && state.CurveID != tls.SecP256r1MLKEM768 {
		t.Fatalf("expected post-quantum hybrid ML-KEM key exchange, got %v", state.CurveID)
	}
	if err := <-done; err != nil {
		t.Fatalf("server handshake failed: %v", err)
	}

	// Verify classical-only client cannot downgrade fleet mTLS.
	classicalCfg := clientCfg.Clone()
	classicalCfg.CurvePreferences = []tls.CurveID{tls.X25519, tls.CurveP256}
	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr == nil {
			defer conn.Close()
			_ = conn.(*tls.Conn).Handshake()
		}
	}()
	if badConn, err := tls.DialWithDialer(&net.Dialer{}, "tcp", ln.Addr().String(), classicalCfg); err == nil {
		badConn.Close()
		t.Fatal("expected classical-only client handshake to be rejected by PQ-only fleet TLS")
	}
}
