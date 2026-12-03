package engines

import (
	"crypto/tls"
	"crypto/x509"
	"errors"

	"hostlier/pkg/workflow"
)

// privateAlias resolves one protected input without allowing competing authorities.
func privateAlias(req workflow.Request, name string) (string, error) {
	secret, input := req.Secrets[name], req.Inputs[name]
	// Two sources for the same trust root would make reviews ambiguous.
	if secret != "" && input != "" {
		return "", errors.New("ambiguous private engine alias")
	}
	if secret != "" { // Resolve exactly one private authority for this engine alias.
		return secret, nil
	}
	return input, nil
}

// trustedTLS attaches an optional private provider CA while preserving hostname checks.
func trustedTLS(base *tls.Config, req workflow.Request) (*tls.Config, error) {
	// No TLS or deliberately weakened driver configuration is ever accepted.
	if base == nil || base.InsecureSkipVerify {
		return nil, errors.New("verified engine TLS required")
	}
	ca, err := privateAlias(req, "caCertificatePEM")
	if err != nil { // Require successful completion before using the returned engine state.
		return nil, err
	}
	config := base.Clone()
	config.MinVersion = tls.VersionTLS12
	// The operating system trust store is sufficient for ordinary public endpoints.
	if ca == "" {
		return config, nil
	}
	if len(ca) > 65536 { // Reject the operation: engine CA certificate exceeds limit.
		return nil, errors.New("engine CA certificate exceeds limit")
	}
	roots, err := x509.SystemCertPool()
	if err != nil { // Require successful completion before using the returned engine state.
		roots = x509.NewCertPool()
	}
	if !roots.AppendCertsFromPEM([]byte(ca)) { // Reject the operation: invalid engine CA certificate.
		return nil, errors.New("invalid engine CA certificate")
	}
	config.RootCAs = roots
	return config, nil
}

// postgresTLS enforces TLS 1.2+ for PostgreSQL, allowing sslmode=require without CA verification when explicitly configured.
func postgresTLS(base *tls.Config, requireMode bool, req workflow.Request) (*tls.Config, error) {
	// Plaintext connections are never permitted in any PostgreSQL TLS mode.
	if base == nil {
		return nil, errors.New("encrypted engine TLS required")
	}
	// Explicit sslmode=require enforces TLS 1.2+ encryption without requiring a trusted CA when no custom CA is supplied.
	if requireMode {
		ca, err := privateAlias(req, "caCertificatePEM")
		// Competing CA sources remain invalid even when sslmode=require is selected.
		if err != nil {
			return nil, err
		}
		// Without a custom CA, preserve sslmode=require while enforcing TLS 1.2+.
		if ca == "" {
			config := base.Clone()
			config.MinVersion = tls.VersionTLS12
			return config, nil
		}
		// When a custom CA is supplied alongside sslmode=require, upgrade to full verified TLS.
		upgraded := base.Clone()
		upgraded.InsecureSkipVerify = false
		return trustedTLS(upgraded, req)
	}
	return trustedTLS(base, req)
}

// exportTrust returns the same private trust representation applications need for their connection.
func exportTrust(outputs map[string]string, req workflow.Request) {
	ca, _ := privateAlias(req, "caCertificatePEM")
	if ca != "" { // Propagate the private provider authority when applications need it.
		outputs["caCertificatePEM"] = ca
	}
}
