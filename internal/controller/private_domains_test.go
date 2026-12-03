package controller

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"hostlier/internal/config"
	"hostlier/internal/model"
)

const privateConfigYAML = `version: 1
domains:
  - example.com
  - corp.internal
private:
  corp.internal:
    allow: [10.0.0.0/8]
    tls:
      mode: files
      certificate: CERT
      key: KEY
`

// writeSelfSigned writes a certificate for hosts and returns its path.
func writeSelfSigned(t *testing.T, dir string, hosts ...string) string {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: hosts[0]}, DNSNames: hosts, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "fullchain.pem")
	os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600)
	return path
}

func newPrivateController(t *testing.T) (*Controller, string) {
	t.Helper()
	dir := t.TempDir()
	cert := writeSelfSigned(t, dir, "*.corp.internal")
	path := filepath.Join(dir, "config.yaml")
	data := strings.NewReplacer("CERT", cert, "KEY", filepath.Join(dir, "privkey.pem")).Replace(privateConfigYAML)
	os.WriteFile(path, []byte(data), 0644)
	cfg, err := config.ReadServer(path)
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(Options{StateDir: filepath.Join(dir, "state"), ConfigPath: path, Config: cfg, Runtime: &recordingRuntime{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeController(t, c) })
	return c, path
}

func TestDomainAPIPreservesPrivateSettings(t *testing.T) {
	c, path := newPrivateController(t)
	before, _ := config.ReadServer(path)
	if status, out := call(t, c, true, "POST", "/v1/domains", map[string]any{"domain": "other.example.net"}, ""); status != 200 {
		t.Fatalf("add domain: %d %v", status, out)
	}
	after, err := config.ReadServer(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after.Private, before.Private) || len(after.Domains) != 3 {
		t.Fatalf("private settings lost on domain add: %+v", after)
	}
	if status, out := call(t, c, true, "DELETE", "/v1/domains/other.example.net", nil, ""); status != 200 {
		t.Fatalf("remove domain: %d %v", status, out)
	}
	after, _ = config.ReadServer(path)
	if !reflect.DeepEqual(after.Private, before.Private) {
		t.Fatalf("private settings lost on domain remove: %+v", after)
	}
}

func TestDomainAPIRefusesToRemovePrivateDomain(t *testing.T) {
	c, path := newPrivateController(t)
	before, _ := os.ReadFile(path)
	status, out := call(t, c, true, "DELETE", "/v1/domains/corp.internal", nil, "")
	if status == 200 || !strings.Contains(mustString(out), "private network settings") {
		t.Fatalf("private domain removed: %d %v", status, out)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(before) {
		t.Fatal("refused removal rewrote the configuration")
	}
}

func mustString(v any) string {
	m, _ := v.(map[string]any)
	if e, ok := m["error"].(map[string]any); ok {
		message, _ := e["message"].(string)
		return message
	}
	message, _ := m["message"].(string)
	return message
}

func TestRouteVisibilityMatchesDomainPolicy(t *testing.T) {
	c, _ := newPrivateController(t)
	project := func(exposure, route string) model.Project {
		return model.Project{Version: 2, Name: "app", Workload: "service", Route: route, Port: 80, Endpoint: &model.Endpoint{Exposure: exposure, Port: 80, Route: route}}
	}
	cases := []struct {
		exposure, route, want string
	}{
		{"internal", "https://admin.corp.internal", ""},
		{"public", "https://web.example.com", ""},
		{"internal", "https://admin.example.com", "ROUTE_NOT_PRIVATE"},
		{"public", "https://web.corp.internal", "ROUTE_PRIVATE"},
		// A one-label wildcard does not cover deeper names, so the deploy fails before mutation.
		{"internal", "https://a.b.corp.internal", "does not cover"},
	}
	for _, tc := range cases {
		_, err := c.routeFree(project(tc.exposure, tc.route))
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error()+errorCode(err), tc.want)) {
			t.Errorf("%s %s: got %v, want %q", tc.exposure, tc.route, err, tc.want)
		}
	}
}

func errorCode(err error) string {
	if e, ok := err.(*model.Error); ok {
		return e.Code
	}
	return ""
}

type fakePrivateReconciler struct {
	recordingRuntime
	mu    sync.Mutex
	calls int
	err   error
	done  chan struct{}
}

func (f *fakePrivateReconciler) ReconcilePrivateCertificates(context.Context) (bool, error) {
	f.mu.Lock()
	f.calls++
	err := f.err
	done := f.done
	f.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		default:
			close(done)
		}
	}
	return err == nil, err
}

func TestTunnelDomainCannotOverlapPrivateDomain(t *testing.T) {
	dir := t.TempDir()
	cfg := model.ServerConfig{
		Version: 1,
		Domains: []string{"example.com", "corp.internal", "sub.tunnels.example.com"},
		Private: map[string]model.PrivateDomain{
			"corp.internal":           {Allow: []string{"10.0.0.0/8"}, TLS: model.DomainTLS{Mode: model.TLSInternal}},
			"sub.tunnels.example.com": {Allow: []string{"10.0.0.0/8"}, TLS: model.DomainTLS{Mode: model.TLSInternal}},
		},
	}
	for name, tunnelDomain := range map[string]string{
		"inside private": "tunnels.corp.internal",
		"same as private": "corp.internal",
		"contains private": "tunnels.example.com",
	} {
		_, err := New(Options{
			StateDir:     filepath.Join(dir, name),
			Config:       cfg,
			Runtime:      &recordingRuntime{},
			Hostname:     "hostlier.example.com",
			TunnelDomain: tunnelDomain,
			TunnelURL:    "https://hostlier.example.com",
		})
		if err == nil || !strings.Contains(err.Error(), "must not overlap private domain") {
			t.Fatalf("%s (%s): got %v", name, tunnelDomain, err)
		}
	}
}

func TestPrivateDomainStartupSyncCleanupAndGenerationBump(t *testing.T) {
	stateDir := t.TempDir()
	cfgA := model.ServerConfig{
		Version: 1,
		Domains: []string{"example.com", "corp.internal"},
		Private: map[string]model.PrivateDomain{
			"corp.internal": {Allow: []string{"10.0.0.0/8"}, TLS: model.DomainTLS{Mode: model.TLSInternal}},
		},
	}
	// First start: immediate startup reconciliation runs and logs failures.
	rec1 := &fakePrivateReconciler{err: errors.New("caddy down"), done: make(chan struct{})}
	c1, err := New(Options{StateDir: stateDir, Config: cfgA, Runtime: rec1})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-rec1.done:
	case <-time.After(2 * time.Second):
		t.Fatal("startup private-domain reconciliation did not run promptly")
	}
	// Wait briefly for the warning log to be recorded after reconcile returns.
	deadline := time.Now().Add(2 * time.Second)
	logged := false
	for time.Now().Before(deadline) {
		c1.mu.Lock()
		for _, e := range c1.state.Events {
			if e.Level == "warn" && strings.Contains(e.Message, "Private domain edge sync failed: caddy down") {
				logged = true
				break
			}
		}
		c1.mu.Unlock()
		if logged {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !logged {
		t.Fatal("startup private-domain sync failure was not logged")
	}
	gen1 := c1.state.Generation
	closeController(t, c1)

	// Restart with edited private allowlist: Generation bumps and startup sync runs.
	cfgB := model.ServerConfig{
		Version: 1,
		Domains: []string{"example.com", "corp.internal"},
		Private: map[string]model.PrivateDomain{
			"corp.internal": {Allow: []string{"100.64.0.0/10"}, TLS: model.DomainTLS{Mode: model.TLSInternal}},
		},
	}
	rec2 := &fakePrivateReconciler{done: make(chan struct{})}
	c2, err := New(Options{StateDir: stateDir, Config: cfgB, Runtime: rec2})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-rec2.done:
	case <-time.After(2 * time.Second):
		t.Fatal("restarted private-domain reconciliation did not run")
	}
	if c2.state.Generation <= gen1 {
		t.Fatalf("editing private config did not bump generation: %d -> %d", gen1, c2.state.Generation)
	}
	gen2 := c2.state.Generation
	closeController(t, c2)

	// Restart with private removed: Generation bumps and immediate cleanup reconcile runs.
	cfgPlain := model.ServerConfig{Version: 1, Domains: []string{"example.com", "corp.internal"}}
	rec3 := &fakePrivateReconciler{done: make(chan struct{})}
	c3, err := New(Options{StateDir: stateDir, Config: cfgPlain, Runtime: rec3})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-rec3.done:
	case <-time.After(2 * time.Second):
		t.Fatal("removing private config did not trigger startup edge cleanup")
	}
	if c3.state.Generation <= gen2 {
		t.Fatalf("removing private config did not bump generation: %d -> %d", gen2, c3.state.Generation)
	}
	closeController(t, c3)
}
