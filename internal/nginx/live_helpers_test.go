package nginx

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// liveEdge owns a real Nginx master, private upstream and trusted local certificate fixture.
type liveEdge struct {
	options  Options
	upstream *httptest.Server
	client   *http.Client
	address  string
	routes   []Route
}

// liveUpstream exposes normal, streamed and upgraded traffic through the proxy.
func liveUpstream(writer http.ResponseWriter, request *http.Request) {
	// Upgrade handling verifies the headers passed by Nginx without a WebSocket dependency.
	if request.Header.Get("Upgrade") == "websocket" {
		connection, buffer, _ := writer.(http.Hijacker).Hijack()
		defer connection.Close()
		buffer.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		buffer.Flush()
		return
	}
	// Flush an event immediately so client-side streaming does not depend on response completion.
	if request.URL.Path == "/stream" {
		writer.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(writer, "data: first\n\n")
		writer.(http.Flusher).Flush()
		time.Sleep(200 * time.Millisecond)
		return
	}
	fmt.Fprint(writer, request.URL.RequestURI())
}

// freeAddress obtains a high loopback port for a standalone proxy fixture.
func freeAddress(t *testing.T) string {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	// Allocate only available local ports and release immediately before fixture startup.
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	return address
}

// assertLiveRequest retries brief reload propagation and checks routing over verified HTTPS.
func assertLiveRequest(t *testing.T, edge *liveEdge, host, path string, status int, body string) {
	t.Helper()
	var failure string
	// A HUP reload may require a short interval before new workers accept connections.
	for attempt := 0; attempt < 30; attempt++ {
		response, err := edge.client.Get("https://" + host + path)
		// TLS or connection readiness failures can be transient during worker replacement.
		if err != nil {
			failure = err.Error()
			time.Sleep(30 * time.Millisecond)
			continue
		}
		data, _ := io.ReadAll(response.Body)
		response.Body.Close()
		// A matching response proves the host, segment boundary and optional rewrite together.
		if response.StatusCode == status && (body == "" || string(data) == body) {
			return
		}
		failure = fmt.Sprintf("status=%d body=%q", response.StatusCode, data)
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal(failure)
}

// writeLiveCertificates creates a trusted local CA certificate for every owned hostname.
func writeLiveCertificates(t *testing.T, o Options, serial int64) *x509.CertPool {
	return writeCertificatesForHosts(t, o, serial, []string{"app.example.test", "controller.example.test"})
}

// writeCertificatesForHosts creates independent certificate stores for coexistence fixtures.
func writeCertificatesForHosts(t *testing.T, o Options, serial int64, hosts []string) *x509.CertPool {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	// Fixture identity generation must use secure randomness just like production certificates.
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "Hostlier local test CA"}, DNSNames: hosts, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	certificate, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	// The certificate must be structurally valid before configuring Nginx.
	if err != nil {
		t.Fatal(err)
	}
	private, _ := x509.MarshalECPrivateKey(key)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate})
	// Both server blocks intentionally share this local fixture certificate.
	for _, host := range template.DNSNames {
		dir := filepath.Join(o.CertificateDirectory, "live", host)
		os.MkdirAll(dir, 0700)
		// Replace inodes like Certbot's renewed lineage so Nginx's SSL object cache observes rotation.
		writeConfig(filepath.Join(dir, "fullchain.pem"), certPEM)
		writeConfig(filepath.Join(dir, "privkey.pem"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: private}))
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(certPEM)
	return roots
}
