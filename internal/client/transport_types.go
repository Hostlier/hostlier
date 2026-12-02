package client

import (
	"crypto/ed25519"
	"net/http"
	"time"
)

// Options selects client transport, trust roots, credentials and request deadline.
type Options struct {
	URL, SocketPath, Token, CAFile string
	Timeout                        time.Duration
}

// Client owns the verified gRPC transport and its server-scoped device credential.
// HTTP carries only the HTTP/2 connection used by Connect gRPC; no JSON-over-HTTP path exists.
type Client struct {
	deviceKey          ed25519.PrivateKey
	HTTP               *http.Client
	URL, Token, Target string
}
