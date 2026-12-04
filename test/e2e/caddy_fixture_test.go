// Isolated Caddy and HTTPS helpers shared by opt-in k3s e2e tests.
package e2e

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hostlier/internal/model"
)

// availablePort reserves an available loopback port for an isolated fixture.
func availablePort(t *testing.T) int {
	t.Helper()
	l, e := net.Listen("tcp", "127.0.0.1:0")
	// Require the explicitly selected local fixture listener to start.
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// fixtureTLS creates a private test CA and wildcard certificate for verified HTTPS.
func fixtureTLS(t *testing.T, dir string) (string, string, *x509.CertPool) {
	t.Helper()
	key, e := rsa.GenerateKey(rand.Reader, 2048)
	// Require fixture key generation before creating its certificate.
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Hostlier isolated E2E CA"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	caDER, e := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	// Require certificate signing before installing fixture TLS files.
	if e != nil {
		t.Fatal(e)
	}
	leafKey, e := rsa.GenerateKey(rand.Reader, 2048)
	// Require fixture key generation before creating its certificate.
	if e != nil {
		t.Fatal(e)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "*.hostlier.test"}, DNSNames: []string{"*.hostlier.test"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, e := x509.CreateCertificate(rand.Reader, leaf, ca, &leafKey.PublicKey, key)
	// Require certificate signing before installing fixture TLS files.
	if e != nil {
		t.Fatal(e)
	}
	certPath, keyPath := filepath.Join(dir, "tls.pem"), filepath.Join(dir, "tls-key.pem")
	// Require the protected fixture file to be written successfully.
	if e = os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); e != nil {
		t.Fatal(e)
	}
	// Require the protected fixture file to be written successfully.
	if e = os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(leafKey)}), 0600); e != nil {
		t.Fatal(e)
	}
	// Persist the isolated CA so multi-process restart fixtures retain certificate validation.
	if e = os.WriteFile(filepath.Join(dir, "ca.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0600); e != nil {
		t.Fatal(e)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))
	return certPath, keyPath, pool
}

// startCaddyFixture starts an isolated TLS Caddy instance and waits for its admin endpoint.
func startCaddyFixture(t *testing.T, binary, dir string) (string, int, *x509.CertPool) {
	t.Helper()
	cert, key, pool := fixtureTLS(t, dir)
	adminPort, httpsPort := availablePort(t), availablePort(t)
	admin := fmt.Sprintf("http://127.0.0.1:%d", adminPort)
	configuration := map[string]any{"admin": map[string]any{"listen": fmt.Sprintf("127.0.0.1:%d", adminPort)}, "apps": map[string]any{"tls": map[string]any{"certificates": map[string]any{"load_files": []any{map[string]string{"certificate": cert, "key": key}}}}, "http": map[string]any{"servers": map[string]any{"hostlier": map[string]any{"listen": []string{fmt.Sprintf("127.0.0.1:%d", httpsPort)}, "tls_connection_policies": []any{map[string]any{}}, "automatic_https": map[string]any{"disable": true}, "routes": []any{}}}}}}
	data, _ := json.Marshal(configuration)
	configPath := filepath.Join(dir, "caddy.json")
	os.WriteFile(configPath, data, 0600)
	logfile, e := os.Create(filepath.Join(dir, "caddy.log"))
	// Require the isolated Caddy log file to open before starting its process.
	if e != nil {
		t.Fatal(e)
	}
	defer logfile.Close()
	command := exec.Command(binary, "run", "--config", configPath)
	command.Env = append(os.Environ(), "XDG_DATA_HOME="+filepath.Join(dir, "caddy-data"), "XDG_CONFIG_HOME="+filepath.Join(dir, "caddy-config"))
	command.Stdout = logfile
	command.Stderr = logfile
	// Require the isolated Caddy process to start before probing its admin endpoint.
	if e = command.Start(); e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	// Observe Caddy exit asynchronously so cleanup can bound shutdown.
	go func() { done <- command.Wait() }()
	// Interrupt Caddy and bound graceful process shutdown before forcing termination.
	t.Cleanup(func() {
		command.Process.Signal(os.Interrupt)
		// Wait for completion or the cancellation and shutdown deadline.
		select {
		// Continue once the fixture process has exited.
		case <-done:
		// Force termination when graceful process shutdown exceeds the deadline.
		case <-time.After(3 * time.Second):
			command.Process.Kill()
		}
	})
	// Poll the isolated Caddy admin endpoint until it responds or its startup deadline expires.
	for deadline := time.Now().Add(10 * time.Second); ; {
		res, e := http.Get(admin + "/config/")
		// Inspect Caddy readiness only after its admin request returns a response.
		if e == nil {
			res.Body.Close()
			// Proceed once the isolated Caddy admin configuration is reachable.
			if res.StatusCode == 200 {
				break
			}
		}
		// Fail the fixture on Caddy not ready.
		if time.Now().After(deadline) {
			logs, _ := os.ReadFile(filepath.Join(dir, "caddy.log"))
			t.Fatalf("Caddy not ready: %s", logs)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return admin, httpsPort, pool
}

// fixtureHTTPSGetter routes verified fixture hostnames to the isolated Caddy listener.
func fixtureHTTPSGetter(t *testing.T, httpsPort int, pool *x509.CertPool) func(string) (int, string) {
	// Connect only to the explicitly selected private fixture endpoint.
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", httpsPort))
		// Expose redirect responses so the fixture can assert mount behavior.
	}}, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	// Read route status and body through the fixture TLS client without following redirects.
	return func(target string) (int, string) {
		t.Helper()
		res, e := client.Get(target)
		// Require the fixture HTTPS request to complete before reading its response.
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(body)
	}
}

// scalingDeploy applies one immutable approved fixture revision.
func scalingDeploy(t *testing.T, ctx context.Context, r model.Runtime, p model.Project, id string) model.Deployment {
	t.Helper()
	out, err := r.Deploy(ctx, p, model.DeployContext{OperationID: id})
	// Failed fixture steps cannot establish readiness.
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// scalingData verifies stable routing and independently written retained application data.
func scalingData(t *testing.T, get func(string) (int, string), address string) {
	t.Helper()
	status, body := get(address)
	// Routed responses must contain the data written before replacement.
	if status != 200 || !strings.Contains(body, "scaling-data") {
		t.Fatalf("data route %d %s", status, body)
	}
}

// crashRequest carries test execution settings to a subprocess that exits without cleanup.
type crashRequest struct {
	State, Admin, Stage string
	Spec                model.Project
}
