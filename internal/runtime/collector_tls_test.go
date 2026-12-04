package runtime

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http/httptest"
	"strings"
	"testing"

	"hostlier/internal/model"
)

// collectorTLSFixture creates a matching disposable certificate and private key without exposing them in output.
func collectorTLSFixture(t *testing.T) *model.CollectorTLS {
	t.Helper()
	server := httptest.NewTLSServer(nil)
	defer server.Close()
	cert := server.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	certificate := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}))
	return &model.CollectorTLS{CA: certificate, Certificate: certificate, PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}))}
}

// TestManagedCollectorTLS validates dedicated credentials and rotation identity.
func TestManagedCollectorTLS(t *testing.T) {
	spec := managedCollectorSpec(t, "k3s")
	spec.TLS = collectorTLSFixture(t)
	p, err := prepareCollector(spec)
	if err != nil || !strings.Contains(p.config, "key_file: /etc/otelcol/tls/client.key") {
		t.Fatalf("TLS configuration failed: %v", err)
	}
	spec.TLS = &model.CollectorTLS{CA: spec.TLS.CA, Certificate: spec.TLS.Certificate, PrivateKey: spec.TLS.PrivateKey + "\n"}
	rotated, err := prepareCollector(spec)
	if err != nil || rotated.revision == p.revision {
		t.Fatalf("TLS rotation was not reflected: %v", err)
	}
	spec.TLS.PrivateKey = "invalid"
	if _, err = prepareCollector(spec); err == nil {
		t.Fatal("malformed client key accepted")
	}
}

// TestManagedCollectorK3sTLS checks Secret-only identity delivery and the public scoped bootstrap contract.
func TestManagedCollectorK3sTLS(t *testing.T) {
	runtime, fixture := collectorKubeRuntime(t)
	spec := managedCollectorSpec(t, "k3s")
	spec.TLS = collectorTLSFixture(t)
	if err := runtime.EnsureCollector(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	daemon := fixture.objects["DaemonSet/"+collectorNamespace+"/"+collectorName]
	raw, _ := json.Marshal(daemon)
	if !strings.Contains(string(raw), collectorTrustHelper) || strings.Contains(string(raw), "PRIVATE KEY") {
		t.Fatal("unsafe bootstrap identity projection")
	}
	before := fixture.writes
	if err := runtime.EnsureCollector(context.Background(), spec); err != nil || fixture.writes != before {
		t.Fatal("unchanged TLS deployment rolled out again")
	}
	config, _ := json.Marshal(fixture.objects["ConfigMap/"+collectorNamespace+"/"+collectorName])
	if strings.Contains(string(config), "PRIVATE KEY") || objectMap(fixture.objects["Secret/"+collectorNamespace+"/hostlier-telemetry"], "data")["client.key"] == nil {
		t.Fatal("TLS identity was not confined to the Secret")
	}
}
