package runtime

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"

	"gopkg.in/yaml.v3"
	"hostlier/internal/model"
)

// collectorTLSFingerprint makes every dedicated credential part of the rollout identity.
func collectorTLSFingerprint(identity *model.CollectorTLS) string {
	raw, _ := json.Marshal(identity)
	return string(raw)
}

// collectorTLSFiles returns dedicated transport files without exposing fleet management keys.
func collectorTLSFiles(identity *model.CollectorTLS) map[string][]byte {
	// Public-certificate deployments retain their existing token-only transport.
	if identity == nil {
		return nil
	}
	return map[string][]byte{"ca.crt": []byte(identity.CA), "client.cert": []byte(identity.Certificate), "client.key": []byte(identity.PrivateKey)}
}

// installMutualTLS validates a complete client identity before any runtime mutation.
func (p *preparedCollector) installMutualTLS(config map[string]any) error {
	identity := p.spec.TLS
	// Bound all private material before parsing or persisting it.
	if len(identity.CA)+len(identity.Certificate)+len(identity.PrivateKey) > 1<<20 {
		return model.Err("COLLECTOR_TLS", "Collector TLS identity exceeds limits")
	}
	roots := x509.NewCertPool()
	_, err := tls.X509KeyPair([]byte(identity.Certificate), []byte(identity.PrivateKey))
	// Neither malformed trust nor mismatched keys may fall back to server-only TLS.
	if !roots.AppendCertsFromPEM([]byte(identity.CA)) || err != nil {
		return model.Err("COLLECTOR_TLS", "Collector TLS identity is invalid")
	}
	exporters, _ := config["exporters"].(map[string]any)
	exporter, _ := exporters["otlp_http/hostlier"].(map[string]any)
	// Bind only the controlled Hostlier exporter, never arbitrary plugin configuration.
	if exporter == nil {
		return model.Err("COLLECTOR_CONFIG", "Collector Hostlier exporter is missing")
	}
	exporter["tls"] = map[string]any{"ca_file": "/etc/otelcol/tls/ca.crt", "cert_file": "/etc/otelcol/tls/client.cert", "key_file": "/etc/otelcol/tls/client.key"}
	raw, err := yaml.Marshal(config)
	p.config = string(raw)
	return err
}
