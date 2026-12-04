package runtime

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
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
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hostlier/internal/model"
)

// TestPrivateDomainsAgainstRealCaddy loads rendered private-domain configuration into a real Caddy.
// It is opt-in: HOSTLIER_CADDY_BIN=/path/to/caddy go test ./internal/runtime -run RealCaddy
func TestPrivateDomainsAgainstRealCaddy(t *testing.T) {
	bin := os.Getenv("HOSTLIER_CADDY_BIN")
	if bin == "" {
		t.Skip("set HOSTLIER_CADDY_BIN to run against a real Caddy")
	}
	dir := t.TempDir()
	const httpsPort, httpPort, adminPort = "18443", "18080", "12019"
	initial := fmt.Sprintf(`{"admin":{"listen":"127.0.0.1:%s"},"apps":{"http":{"http_port":%s,"https_port":%s,"servers":{"hostlier":{"listen":[":%s"]}}}}}`, adminPort, httpPort, httpsPort, httpsPort)
	configPath := writeFile(t, dir, "caddy.json", []byte(initial))
	cmd := exec.Command(bin, "run", "--config", configPath)
	cmd.Env = append(os.Environ(), "HOME="+dir, "XDG_DATA_HOME="+filepath.Join(dir, "data"), "XDG_CONFIG_HOME="+filepath.Join(dir, "config"))
	logs, _ := os.Create(filepath.Join(dir, "caddy.log"))
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
		if t.Failed() {
			data, _ := os.ReadFile(filepath.Join(dir, "caddy.log"))
			t.Logf("caddy log:\n%s", data)
		}
	})
	admin := "http://127.0.0.1:" + adminPort
	waitFor(t, func() bool { res, err := http.Get(admin + "/config/"); return err == nil && res.Body.Close() == nil })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok:"+r.Host) }))
	defer upstream.Close()
	edgeIP := nonLoopbackIPv4(t)

	// files: a wildcard certificate from an operator CA.
	filesCA := newTestCA(t)
	leafPEM, leafKey := filesCA.leaf(t, "*.files.internal")
	filesCert := writeFile(t, dir, "files-fullchain.pem", leafPEM)
	filesKey := writeFile(t, dir, "files-privkey.pem", leafKey)
	filesRoot := writeFile(t, dir, "files-root.pem", filesCA.pem)
	// ca: an operator root (no key on this host) and an intermediate that Caddy signs with.
	opRoot := newTestCA(t)
	interPEM, interKeyPEM := opRoot.intermediate(t)
	opRootFile := writeFile(t, dir, "op-root.pem", opRoot.pem)
	interFile := writeFile(t, dir, "op-inter.pem", interPEM)
	interKeyFile := writeFile(t, dir, "op-inter.key", interKeyPEM)

	private := map[string]model.PrivateDomain{
		"files.internal": {Allow: []string{"10.99.0.0/16"}, TLS: model.DomainTLS{Mode: model.TLSFiles, Certificate: filesCert, Key: filesKey, CA: filesRoot}},
		"int.internal":   {Allow: []string{edgeIP + "/32"}, TLS: model.DomainTLS{Mode: model.TLSInternal}},
		"ca.internal":    {Allow: []string{"10.99.0.0/16"}, TLS: model.DomainTLS{Mode: model.TLSCA, Certificate: interFile, Key: interKeyFile, CA: opRootFile}},
	}
	rt, err := New(Options{CaddyAdmin: admin, StateDir: filepath.Join(dir, "state"), PrivateDomains: private, HealthTimeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	r := rt.(*K3s).base
	r.testEdgePort = httpsPort
	upstreamAddr := strings.TrimPrefix(upstream.URL, "http://")
	s := state{Apps: map[string]appRecord{}}
	for _, name := range []string{"files", "int", "ca"} {
		app := routedApp(name, "internal", "https://app."+name+".internal")
		app.Upstream = upstreamAddr
		s.Apps[name] = app
	}
	if err := r.save(s); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := r.caddy(ctx, s); err != nil {
		t.Fatalf("Caddy rejected private-domain configuration: %v", err)
	}

	// Each mode serves a certificate the domain's trust roots accept, through the loopback gate.
	for _, name := range []string{"files", "int", "ca"} {
		if err := r.publicProbeReady(ctx, "https://app."+name+".internal/", true); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// The ca mode leaf is signed by the operator intermediate, not a Caddy-generated one.
	if leaf := servedLeaf(t, r, "127.0.0.1:"+httpsPort, "app.ca.internal"); leaf.Issuer.CommonName != "Test Intermediate" {
		t.Fatalf("ca mode issuer = %q", leaf.Issuer.CommonName)
	}
	// Non-loopback clients outside allow are refused; allowed clients reach the app.
	if code := gatedStatus(t, r, edgeIP+":"+httpsPort, "app.files.internal"); code != http.StatusForbidden {
		t.Fatalf("disallowed client got %d", code)
	}
	if code := gatedStatus(t, r, edgeIP+":"+httpsPort, "app.int.internal"); code != http.StatusOK {
		t.Fatalf("allowed client got %d", code)
	}

	// Rotating the files certificate reaches the running edge without a deployment.
	before := servedLeaf(t, r, "127.0.0.1:"+httpsPort, "app.files.internal").SerialNumber
	rotated, rotatedKey := filesCA.leaf(t, "*.files.internal")
	writeFile(t, dir, "files-fullchain.pem", rotated)
	writeFile(t, dir, "files-privkey.pem", rotatedKey)
	if changed, err := r.ReconcilePrivateCertificates(ctx); err != nil || !changed {
		t.Fatalf("rotation: changed=%v err=%v", changed, err)
	}
	var after *big.Int
	waitFor(t, func() bool {
		after = servedLeaf(t, r, "127.0.0.1:"+httpsPort, "app.files.internal").SerialNumber
		return after.Cmp(before) != 0
	})

	// Private hostnames must never be sent to a public ACME CA (or appear in its CT logs).
	logData, _ := os.ReadFile(filepath.Join(dir, "caddy.log"))
	for _, line := range strings.Split(string(logData), "\n") {
		if strings.Contains(line, ".internal") && (strings.Contains(line, "letsencrypt") || strings.Contains(line, "zerossl") || strings.Contains(line, "\"issuer\":\"acme")) {
			t.Fatalf("private host reached public ACME: %s", line)
		}
	}
	if os.Getenv("HOSTLIER_CADDY_LOG") != "" {
		os.WriteFile(os.Getenv("HOSTLIER_CADDY_LOG"), logData, 0600)
	}

	// Dropping private domains removes every owned TLS and PKI object and Caddy accepts the result.
	plain, err := New(Options{CaddyAdmin: admin, StateDir: filepath.Join(dir, "state"), SkipPublicHTTPSProbe: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := plain.(*K3s).base.caddy(ctx, state{Apps: map[string]appRecord{}}); err != nil {
		t.Fatalf("Caddy rejected cleanup: %v", err)
	}
	res, err := http.Get(admin + "/config/apps/")
	if err != nil {
		t.Fatal(err)
	}
	var apps map[string]any
	json.NewDecoder(res.Body).Decode(&apps)
	res.Body.Close()
	if apps["tls"] != nil || apps["pki"] != nil {
		t.Fatalf("owned configuration survived cleanup: %v", apps)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("condition not reached")
}

func nonLoopbackIPv4(t *testing.T) string {
	t.Helper()
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if ip, ok := a.(*net.IPNet); ok && ip.IP.To4() != nil && !ip.IP.IsLoopback() {
			return ip.IP.String()
		}
	}
	t.Skip("no non-loopback IPv4 address for the gate check")
	return ""
}

// servedLeaf returns the certificate the edge presents for host, verified with the domain's roots.
func servedLeaf(t *testing.T, r *Runtime, address, host string) *x509.Certificate {
	t.Helper()
	roots, _, err := r.edgeRoots(context.Background(), host)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := tls.Dial("tcp", address, &tls.Config{ServerName: host, RootCAs: roots})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	return conn.ConnectionState().PeerCertificates[0]
}

// gatedStatus sends one request from a non-loopback source address.
func gatedStatus(t *testing.T, r *Runtime, address, host string) int {
	t.Helper()
	roots, _, err := r.edgeRoots(context.Background(), host)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{ServerName: host, RootCAs: roots},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, address)
		},
	}}
	res, err := client.Get("https://" + host + "/")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

// intermediate issues a signing intermediate under the test root.
func (ca testCA) intermediate(t *testing.T) (certPEM, keyPEM []byte) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	template := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "Test Intermediate"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalECPrivateKey(key)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}
