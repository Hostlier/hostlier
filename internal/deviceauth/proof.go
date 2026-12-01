// Package deviceauth binds API requests to the enrolled device, server session and exact request bytes.
package deviceauth

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
)

// Credential keeps a device private key with its token in the owner-only credential store.
type Credential struct {
	Token      string `json:"token"`
	PrivateKey string `json:"privateKey"`
}

// EncodeCredential stores no private material in public profile metadata.
func EncodeCredential(token string, key ed25519.PrivateKey) string {
	data, _ := json.Marshal(Credential{Token: token, PrivateKey: base64.RawStdEncoding.EncodeToString(key)})
	return "device-v1:" + base64.RawStdEncoding.EncodeToString(data)
}

// Message is the domain-separated transcript signed by each enrolled device.
func Message(epoch, method, uri, timestamp, nonce string, body []byte) []byte {
	hash := sha256.Sum256(body)
	return []byte(strings.Join([]string{"hostlier-device-v1", epoch, method, uri, timestamp, nonce, hex.EncodeToString(hash[:])}, "\x00"))
}
