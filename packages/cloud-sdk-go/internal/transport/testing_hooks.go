package transport

import (
	"crypto/ed25519"
	"net/http"
)

// NewDirect creates a transport client directly for in-process SDK test servers.
// This file is excluded from bundled CLI assets so consumer copies expose only
// hardened credential-file and private-socket constructors.
func NewDirect(origin, token string, key ed25519.PrivateKey, httpClient *http.Client) *Client {
	return &Client{origin: origin, token: token, key: key, http: httpClient}
}

// SetHTTPClient replaces the underlying HTTP client in SDK integration tests.
func (c *Client) SetHTTPClient(httpClient *http.Client) {
	c.http = httpClient
}
