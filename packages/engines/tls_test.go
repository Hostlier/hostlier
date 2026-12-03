package engines

import (
	"crypto/tls"
	"testing"

	"hostlier/pkg/workflow"
)

// TestProviderTrustBoundary requires valid private authorities and preserves strict certificate verification.
func TestProviderTrustBoundary(t *testing.T) {
	req := workflow.Request{Inputs: map[string]string{"caCertificatePEM": dockerCertificates(t).ca}}
	config, err := trustedTLS(&tls.Config{ServerName: "localhost"}, req)
	// A supplied CA must become a trust root without weakening hostname validation.
	if err != nil || config.RootCAs == nil || config.InsecureSkipVerify || config.ServerName != "localhost" {
		t.Fatal("invalid provider trust configuration")
	}
	req.Inputs["caCertificatePEM"] = "not a certificate"
	// Malformed input cannot silently fall back to ordinary system trust.
	if _, err = trustedTLS(&tls.Config{}, req); err == nil {
		t.Fatal("invalid certificate accepted")
	}
	req.Secrets = map[string]string{"caCertificatePEM": "competing authority"}
	// Two private sources cannot compete for trust configuration.
	if _, err = trustedTLS(&tls.Config{}, req); err == nil {
		t.Fatal("ambiguous CA accepted")
	}
}

// TestPostgresTLSRequireMode enforces TLS 1.2+ without CA verification when sslmode=require is explicitly configured.
func TestPostgresTLSRequireMode(t *testing.T) {
	req := workflow.Request{}
	// Plaintext connections remain rejected even in require mode.
	if _, err := postgresTLS(nil, true, req); err == nil {
		t.Fatal("plaintext accepted in require mode")
	}
	cfg, err := postgresTLS(&tls.Config{InsecureSkipVerify: true}, true, req)
	// Require mode preserves InsecureSkipVerify while enforcing TLS 1.2+.
	if err != nil || !cfg.InsecureSkipVerify || cfg.MinVersion != tls.VersionTLS12 {
		t.Fatalf("unexpected require mode TLS config: %+v %v", cfg, err)
	}
	// Non-require mode still rejects unverified TLS configurations.
	if _, err = postgresTLS(&tls.Config{InsecureSkipVerify: true}, false, req); err == nil {
		t.Fatal("unverified TLS accepted outside require mode")
	}
}
