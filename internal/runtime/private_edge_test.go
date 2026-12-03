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
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"hostlier/internal/model"
)

// fakeCaddy records loads against an in-memory configuration.
type fakeCaddy struct {
	mu      sync.Mutex
	config  map[string]any
	loads   int
	headers []string
	server  *httptest.Server
}

func newFakeCaddy(t *testing.T, initial string) *fakeCaddy {
	t.Helper()
	f := &fakeCaddy{config: map[string]any{}}
	if initial != "" {
		if err := json.Unmarshal([]byte(initial), &f.config); err != nil {
			t.Fatal(err)
		}
	}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.URL.Path {
		case "/config/":
			json.NewEncoder(w).Encode(f.config)
		case "/load":
			f.loads++
			f.headers = append(f.headers, r.Header.Get("Cache-Control"))
			next := map[string]any{}
			if err := json.NewDecoder(r.Body).Decode(&next); err != nil {
				t.Error(err)
			}
			f.config = next
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeCaddy) snapshot() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, _ := json.Marshal(f.config)
	out := map[string]any{}
	json.Unmarshal(data, &out)
	return out
}

func jsonPath(m map[string]any, keys ...string) any {
	var current any = m
	for _, key := range keys {
		next, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = next[key]
	}
	return current
}

func edgeRuntime(t *testing.T, f *fakeCaddy, private map[string]model.PrivateDomain) *Runtime {
	t.Helper()
	r, err := New(Options{CaddyAdmin: f.server.URL, StateDir: t.TempDir(), SkipPublicHTTPSProbe: true, PrivateDomains: private})
	if err != nil {
		t.Fatal(err)
	}
	return r.(*Runtime)
}

func routedApp(name, exposure, route string) appRecord {
	return appRecord{
		Deployment: model.Deployment{Name: name, Status: "running"},
		Spec:       model.Project{Version: 2, Name: name, Workload: "service", Route: route, Port: 8080, Endpoint: &model.Endpoint{Exposure: exposure, Port: 8080, Route: route}},
		Upstream:   "127.0.0.1:18080",
	}
}

// testCA issues certificates for private-domain tests.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func newTestCA(t *testing.T) testCA {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test Root"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return testCA{cert: cert, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

func (ca testCA) leaf(t *testing.T, hosts ...string) (certPEM, keyPEM []byte) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	template := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: hosts[0]}, DNSNames: hosts, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalECPrivateKey(key)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

func writeFile(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPublicOnlyEdgeIsUnchangedByPrivateDomainSupport(t *testing.T) {
	f := newFakeCaddy(t, `{"apps":{"tls":{"automation":{"policies":[{"@id":"operator","subjects":["x.example.com"]}]}}}}`)
	r := edgeRuntime(t, f, nil)
	app := routedApp("web", "public", "https://web.apps.example.com")
	if err := r.caddy(context.Background(), state{Apps: map[string]appRecord{"web": app}}); err != nil {
		t.Fatal(err)
	}
	got := f.snapshot()
	if f.headers[0] != "" {
		t.Fatalf("public-only publication forced a reload: %q", f.headers[0])
	}
	if jsonPath(got, "apps", "pki") != nil || jsonPath(got, "apps", "http", "servers", "hostlier", "automatic_https") != nil {
		t.Fatalf("public-only publication rendered private configuration: %v", got)
	}
	policies := jsonPath(got, "apps", "tls", "automation", "policies").([]any)
	if len(policies) != 1 || policies[0].(map[string]any)["@id"] != "operator" {
		t.Fatalf("operator TLS policy changed: %v", policies)
	}
	want, _ := applicationEdgeRoute(app)
	data, _ := json.Marshal(want)
	var expected any
	json.Unmarshal(data, &expected)
	routes := jsonPath(got, "apps", "http", "servers", "hostlier", "routes").([]any)
	if !reflect.DeepEqual(routes[0], expected) {
		t.Fatalf("public route changed:\n got %v\nwant %v", routes[0], expected)
	}
}

func TestPrivateFilesDomainGatesRoutesAndReloadsRotatedFiles(t *testing.T) {
	dir := t.TempDir()
	ca := newTestCA(t)
	certPEM, keyPEM := ca.leaf(t, "*.corp.internal")
	cert := writeFile(t, dir, "fullchain.pem", certPEM)
	key := writeFile(t, dir, "privkey.pem", keyPEM)
	f := newFakeCaddy(t, `{"apps":{"tls":{"certificates":{"load_files":[{"certificate":"/op.pem","key":"/op.key","tags":["operator"]}]}}}}`)
	private := map[string]model.PrivateDomain{"corp.internal": {Allow: []string{"10.0.0.0/8"}, TLS: model.DomainTLS{Mode: model.TLSFiles, Certificate: cert, Key: key}}}
	r := edgeRuntime(t, f, private)
	s := state{Apps: map[string]appRecord{
		"web":   routedApp("web", "public", "https://web.apps.example.com"),
		"admin": routedApp("admin", "internal", "https://admin.corp.internal"),
	}}
	if err := r.save(s); err != nil {
		t.Fatal(err)
	}
	if err := r.caddy(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	got := f.snapshot()
	files := jsonPath(got, "apps", "tls", "certificates", "load_files").([]any)
	if len(files) != 2 || files[0].(map[string]any)["certificate"] != "/op.pem" || files[1].(map[string]any)["certificate"] != cert {
		t.Fatalf("unexpected load_files: %v", files)
	}
	skip := jsonPath(got, "apps", "http", "servers", "hostlier", "automatic_https", "skip_certificates").([]any)
	if len(skip) != 1 || skip[0] != "admin.corp.internal" {
		t.Fatalf("private host may fall back to public ACME: %v", skip)
	}
	routes := jsonPath(got, "apps", "http", "servers", "hostlier", "routes").([]any)
	for _, raw := range routes {
		route := raw.(map[string]any)
		ranges := gateRanges(route)
		switch route["@id"] {
		case "hostlier-app-admin":
			if !reflect.DeepEqual(ranges, []any{"10.0.0.0/8", "127.0.0.0/8", "::1/128"}) {
				t.Fatalf("private route gate = %v", ranges)
			}
		case "hostlier-app-web":
			if ranges != nil {
				t.Fatalf("public route was gated: %v", ranges)
			}
		}
	}
	// Unchanged files do not force another reload; a rotated certificate does.
	if err := r.caddy(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if changed, err := r.ReconcilePrivateCertificates(context.Background()); err != nil || changed {
		t.Fatalf("unchanged files reconciled: changed=%v err=%v", changed, err)
	}
	rotated, rotatedKey := ca.leaf(t, "*.corp.internal")
	writeFile(t, dir, "fullchain.pem", rotated)
	writeFile(t, dir, "privkey.pem", rotatedKey)
	if changed, err := r.ReconcilePrivateCertificates(context.Background()); err != nil || !changed {
		t.Fatalf("rotation not reconciled: changed=%v err=%v", changed, err)
	}
	if !reflect.DeepEqual(f.headers, []string{"must-revalidate", "", "must-revalidate"}) {
		t.Fatalf("reload headers = %v", f.headers)
	}
}

// gateRanges extracts the allowed networks of a gated route, or nil when ungated.
func gateRanges(route map[string]any) any {
	handle, _ := route["handle"].([]any)
	if len(handle) != 1 {
		return nil
	}
	routes, _ := handle[0].(map[string]any)["routes"].([]any)
	if len(routes) != 2 {
		return nil
	}
	match, _ := routes[0].(map[string]any)["match"].([]any)
	if len(match) != 1 {
		return nil
	}
	not, _ := match[0].(map[string]any)["not"].([]any)
	if len(not) != 1 {
		return nil
	}
	return jsonPath(not[0].(map[string]any), "remote_ip", "ranges")
}

func TestPrivateIssuerModesRenderOwnedPoliciesAndAuthorities(t *testing.T) {
	dir := t.TempDir()
	root := writeFile(t, dir, "root.pem", newTestCA(t).pem)
	inter := writeFile(t, dir, "inter.pem", []byte("intermediate"))
	interKey := writeFile(t, dir, "inter.key", []byte("key"))
	mac := writeFile(t, dir, "eab.key", []byte("secret-mac"))
	f := newFakeCaddy(t, `{"apps":{"tls":{"automation":{"policies":[{"@id":"hostlier-private-stale.internal","subjects":["old.stale.internal"]},{"subjects":["op.example.com"]}]}},"pki":{"certificate_authorities":{"hostlier-private-stale-internal":{},"operator":{}}}}}`)
	private := map[string]model.PrivateDomain{
		"int.internal":  {Allow: []string{"10.0.0.0/8"}, TLS: model.DomainTLS{Mode: model.TLSInternal}},
		"ca.internal":   {Allow: []string{"10.0.0.0/8"}, TLS: model.DomainTLS{Mode: model.TLSCA, Certificate: inter, Key: interKey, CA: root}},
		"acme.internal": {Allow: []string{"10.0.0.0/8"}, TLS: model.DomainTLS{Mode: model.TLSACME, Directory: "https://vault.corp:8200/v1/pki/acme/directory", CA: root, EAB: &model.DomainEAB{KeyID: "kid-1", MACKeyFile: mac}}},
	}
	r := edgeRuntime(t, f, private)
	s := state{Apps: map[string]appRecord{
		"a": routedApp("a", "internal", "https://a.int.internal"),
		"b": routedApp("b", "internal", "https://b.ca.internal"),
		"c": routedApp("c", "internal", "https://c.acme.internal"),
	}}
	if err := r.caddy(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	got := f.snapshot()
	policies := jsonPath(got, "apps", "tls", "automation", "policies").([]any)
	ids := []string{}
	for _, p := range policies {
		id, _ := p.(map[string]any)["@id"].(string)
		ids = append(ids, id)
	}
	if !reflect.DeepEqual(ids, []string{"hostlier-private-acme.internal", "hostlier-private-ca.internal", "hostlier-private-int.internal", ""}) {
		t.Fatalf("policies = %v", ids)
	}
	acme := policies[0].(map[string]any)["issuers"].([]any)[0].(map[string]any)
	if acme["ca"] != "https://vault.corp:8200/v1/pki/acme/directory" || jsonPath(acme, "external_account", "mac_key") != "{file."+mac+"}" || !reflect.DeepEqual(acme["trusted_roots_pem_files"], []any{root}) {
		t.Fatalf("acme issuer = %v", acme)
	}
	if strings.Contains(mustJSON(got), "secret-mac") {
		t.Fatal("EAB MAC key copied into Caddy configuration")
	}
	caID := privateCAID("ca.internal")
	if jsonPath(policies[1].(map[string]any), "issuers").([]any)[0].(map[string]any)["ca"] != caID {
		t.Fatalf("ca policy = %v", policies[1])
	}
	authorities := jsonPath(got, "apps", "pki", "certificate_authorities").(map[string]any)
	if len(authorities) != 3 || authorities["operator"] == nil || authorities["hostlier-private"] == nil || authorities[caID] == nil {
		t.Fatalf("authorities = %v", authorities)
	}
	ca := authorities[caID].(map[string]any)
	if ca["install_trust"] != false || jsonPath(ca, "root", "certificate") != root || jsonPath(ca, "root", "private_key") != nil || jsonPath(ca, "intermediate", "private_key") != interKey {
		t.Fatalf("operator CA = %v", ca)
	}
}

func mustJSON(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

func TestOwnedPrivateConfigurationRemovedWhenPrivateDomainsAreDropped(t *testing.T) {
	f := newFakeCaddy(t, `{"apps":{"tls":{"certificates":{"load_files":[{"certificate":"/a","key":"/b","tags":["hostlier-private"]}]},"automation":{"policies":[{"@id":"hostlier-private-corp.internal","subjects":["a.corp.internal"]}]}},"pki":{"certificate_authorities":{"hostlier-private":{}}},"http":{"servers":{"hostlier":{"listen":[":443"],"automatic_https":{"skip_certificates":["a.corp.internal"]}}}}}}`)
	r := edgeRuntime(t, f, nil)
	if err := r.caddy(context.Background(), state{Apps: map[string]appRecord{}}); err != nil {
		t.Fatal(err)
	}
	got := f.snapshot()
	if jsonPath(got, "apps", "tls") != nil || jsonPath(got, "apps", "pki") != nil || jsonPath(got, "apps", "http", "servers", "hostlier", "automatic_https") != nil {
		t.Fatalf("owned private configuration survived: %v", got)
	}
}

func TestInternalExposureOutsidePrivateDomainFailsClosed(t *testing.T) {
	f := newFakeCaddy(t, "")
	r := edgeRuntime(t, f, nil)
	if err := r.caddy(context.Background(), state{Apps: map[string]appRecord{"x": routedApp("x", "internal", "https://x.apps.example.com")}}); err != nil {
		t.Fatal(err)
	}
	routes := jsonPath(f.snapshot(), "apps", "http", "servers", "hostlier", "routes").([]any)
	if ranges := gateRanges(routes[0].(map[string]any)); !reflect.DeepEqual(ranges, []any{"127.0.0.0/8", "::1/128"}) {
		t.Fatalf("internal route outside a private domain is reachable: %v", ranges)
	}
}

func TestPrivateDomainsRequireCaddyEdge(t *testing.T) {
	private := map[string]model.PrivateDomain{"corp.internal": {Allow: []string{"10.0.0.0/8"}, TLS: model.DomainTLS{Mode: model.TLSInternal}}}
	for _, proxy := range []string{"nginx", "nginx-existing", "nginx-gateway"} {
		_, err := New(Options{Proxy: proxy, StateDir: t.TempDir(), PrivateDomains: private})
		if err == nil || !strings.Contains(err.Error(), "Caddy edge") {
			t.Fatalf("%s accepted private domains: %v", proxy, err)
		}
	}
}

func TestMissingPrivateCertificateStopsPublication(t *testing.T) {
	f := newFakeCaddy(t, "")
	private := map[string]model.PrivateDomain{"corp.internal": {Allow: []string{"10.0.0.0/8"}, TLS: model.DomainTLS{Mode: model.TLSFiles, Certificate: "/nonexistent/cert.pem", Key: "/nonexistent/key.pem"}}}
	r := edgeRuntime(t, f, private)
	err := r.caddy(context.Background(), state{Apps: map[string]appRecord{}})
	if err == nil || !strings.Contains(err.Error(), "/nonexistent/cert.pem") || f.loads != 0 {
		t.Fatalf("publication continued without certificate material: err=%v loads=%d", err, f.loads)
	}
}

func TestPrivateProbeUsesLocalEdgeAndDomainRoot(t *testing.T) {
	dir := t.TempDir()
	ca := newTestCA(t)
	certPEM, keyPEM := ca.leaf(t, "*.corp.internal")
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The probe must keep the private Host so the edge selects the private route.
		if r.Host != "admin.corp.internal" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{pair}}
	server.StartTLS()
	defer server.Close()
	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	root := writeFile(t, dir, "root.pem", ca.pem)
	private := map[string]model.PrivateDomain{"corp.internal": {Allow: []string{"10.0.0.0/8"}, TLS: model.DomainTLS{Mode: model.TLSFiles, Certificate: root, Key: root, CA: root}}}
	rt, err := New(Options{StateDir: dir, PrivateDomains: private, HealthTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	r := rt.(*Runtime)
	r.testEdgePort = port
	// admin.corp.internal does not resolve here; success proves the probe used the local edge and private root.
	if err := r.publicProbeReady(context.Background(), "https://admin.corp.internal/health", true); err != nil {
		t.Fatal(err)
	}
	// Without the domain root the same certificate is rejected.
	private["corp.internal"] = model.PrivateDomain{Allow: []string{"10.0.0.0/8"}, TLS: model.DomainTLS{Mode: model.TLSFiles, Certificate: root, Key: root}}
	r.options.HealthTimeout = 1500 * time.Millisecond
	if err := r.publicProbeReady(context.Background(), "https://admin.corp.internal/health", true); err == nil || !strings.Contains(err.Error(), "Private HTTPS not ready") {
		t.Fatalf("untrusted private certificate accepted: %v", err)
	}
}

func TestPrivateCAIDsDoNotCollide(t *testing.T) {
	dir := t.TempDir()
	rootA := writeFile(t, dir, "root-a.pem", newTestCA(t).pem)
	rootB := writeFile(t, dir, "root-b.pem", newTestCA(t).pem)
	inter := writeFile(t, dir, "inter.pem", []byte("intermediate"))
	key := writeFile(t, dir, "inter.key", []byte("key"))
	f := newFakeCaddy(t, "")
	private := map[string]model.PrivateDomain{
		"a.b.internal": {Allow: []string{"10.0.0.0/8"}, TLS: model.DomainTLS{Mode: model.TLSCA, Certificate: inter, Key: key, CA: rootA}},
		"a-b.internal": {Allow: []string{"10.0.0.0/8"}, TLS: model.DomainTLS{Mode: model.TLSCA, Certificate: inter, Key: key, CA: rootB}},
	}
	r := edgeRuntime(t, f, private)
	s := state{Apps: map[string]appRecord{
		"x": routedApp("x", "internal", "https://x.a.b.internal"),
		"y": routedApp("y", "internal", "https://y.a-b.internal"),
	}}
	if err := r.caddy(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	idA, idB := privateCAID("a.b.internal"), privateCAID("a-b.internal")
	if idA == idB {
		t.Fatalf("CA IDs collided: %q", idA)
	}
	authorities := jsonPath(f.snapshot(), "apps", "pki", "certificate_authorities").(map[string]any)
	if len(authorities) != 2 || jsonPath(authorities[idA].(map[string]any), "root", "certificate") != rootA || jsonPath(authorities[idB].(map[string]any), "root", "certificate") != rootB {
		t.Fatalf("authorities = %v", authorities)
	}
}

func TestApplySkipCertificatesPreservesOperatorEntries(t *testing.T) {
	dir := t.TempDir()
	ca := newTestCA(t)
	certPEM, keyPEM := ca.leaf(t, "*.corp.internal")
	cert := writeFile(t, dir, "fullchain.pem", certPEM)
	key := writeFile(t, dir, "privkey.pem", keyPEM)
	f := newFakeCaddy(t, `{"apps":{"http":{"servers":{"hostlier":{"listen":[":443"],"automatic_https":{"skip_certificates":["op.example.com"]}}}}}}`)

	// Public-only publication must never remove operator skip_certificates.
	pub := edgeRuntime(t, f, nil)
	if err := pub.caddy(context.Background(), state{Apps: map[string]appRecord{"web": routedApp("web", "public", "https://web.example.com")}}); err != nil {
		t.Fatal(err)
	}
	skip := jsonPath(f.snapshot(), "apps", "http", "servers", "hostlier", "automatic_https", "skip_certificates").([]any)
	if !reflect.DeepEqual(skip, []any{"op.example.com"}) {
		t.Fatalf("public-only edge altered operator skip_certificates: %v", skip)
	}

	// Adding a files-backed private domain merges its host alongside the operator entry.
	private := map[string]model.PrivateDomain{"corp.internal": {Allow: []string{"10.0.0.0/8"}, TLS: model.DomainTLS{Mode: model.TLSFiles, Certificate: cert, Key: key}}}
	priv := edgeRuntime(t, f, private)
	if err := priv.caddy(context.Background(), state{Apps: map[string]appRecord{"admin": routedApp("admin", "internal", "https://admin.corp.internal")}}); err != nil {
		t.Fatal(err)
	}
	skip = jsonPath(f.snapshot(), "apps", "http", "servers", "hostlier", "automatic_https", "skip_certificates").([]any)
	if !reflect.DeepEqual(skip, []any{"op.example.com", "admin.corp.internal"}) {
		t.Fatalf("private edge overwrote operator skip_certificates: %v", skip)
	}

	// Dropping private domains removes only the Hostlier-owned entry and keeps the operator entry.
	if err := pub.caddy(context.Background(), state{Apps: map[string]appRecord{}}); err != nil {
		t.Fatal(err)
	}
	skip = jsonPath(f.snapshot(), "apps", "http", "servers", "hostlier", "automatic_https", "skip_certificates").([]any)
	if !reflect.DeepEqual(skip, []any{"op.example.com"}) {
		t.Fatalf("cleanup removed operator skip_certificates: %v", skip)
	}
}

func TestReconcilePrivateCertificatesCleansUpRemovedPrivateDomains(t *testing.T) {
	dir := t.TempDir()
	ca := newTestCA(t)
	certPEM, keyPEM := ca.leaf(t, "*.corp.internal")
	cert := writeFile(t, dir, "fullchain.pem", certPEM)
	key := writeFile(t, dir, "privkey.pem", keyPEM)
	f := newFakeCaddy(t, "")
	stateDir := t.TempDir()
	private := map[string]model.PrivateDomain{"corp.internal": {Allow: []string{"10.0.0.0/8"}, TLS: model.DomainTLS{Mode: model.TLSFiles, Certificate: cert, Key: key}}}
	rt, err := New(Options{CaddyAdmin: f.server.URL, StateDir: stateDir, SkipPublicHTTPSProbe: true, PrivateDomains: private})
	if err != nil {
		t.Fatal(err)
	}
	s := state{Apps: map[string]appRecord{"admin": routedApp("admin", "internal", "https://admin.corp.internal")}}
	if err := rt.(*Runtime).save(s); err != nil {
		t.Fatal(err)
	}
	if err := rt.(*Runtime).caddy(context.Background(), s); err != nil {
		t.Fatal(err)
	}

	// Restart without private domains: ReconcilePrivateCertificates detects leftovers and cleans Caddy up.
	plainRT, err := New(Options{CaddyAdmin: f.server.URL, StateDir: stateDir, SkipPublicHTTPSProbe: true})
	if err != nil {
		t.Fatal(err)
	}
	plain := plainRT.(*Runtime)
	changed, err := plain.ReconcilePrivateCertificates(context.Background())
	if err != nil || !changed {
		t.Fatalf("expected cleanup reconcile: changed=%v err=%v", changed, err)
	}
	got := f.snapshot()
	if jsonPath(got, "apps", "tls") != nil || jsonPath(got, "apps", "pki") != nil || jsonPath(got, "apps", "http", "servers", "hostlier", "automatic_https") != nil {
		t.Fatalf("owned private configuration survived reconcile cleanup: %v", got)
	}
	routes := jsonPath(got, "apps", "http", "servers", "hostlier", "routes").([]any)
	if ranges := gateRanges(routes[0].(map[string]any)); !reflect.DeepEqual(ranges, []any{"127.0.0.0/8", "::1/128"}) {
		t.Fatalf("orphaned internal route was not tightened to loopback-only: %v", ranges)
	}
	// A second reconcile is a no-op once Caddy is clean.
	loadsBefore := f.loads
	if changed, err := plain.ReconcilePrivateCertificates(context.Background()); err != nil || changed || f.loads != loadsBefore {
		t.Fatalf("clean edge reloaded again: changed=%v err=%v loads=%d->%d", changed, err, loadsBefore, f.loads)
	}
}
