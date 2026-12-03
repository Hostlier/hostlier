package runtime

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"

	"hostlier/internal/config"
	"hostlier/internal/model"
)

// Identifiers for Caddy objects owned by private-domain rendering. Anything else is preserved.
const (
	privateLoadTag       = "hostlier-private"
	privateSkipTagPrefix = "hostlier-private-skip:"
	privatePolicyID      = "hostlier-private-"
	privateInternalCA    = "hostlier-private"
	privateCAPrefix      = "hostlier-private-"
	privateFileMaxSize   = 1 << 20
)

// loopbackRanges always reach private routes so the controller can verify readiness through the local edge.
var loopbackRanges = []string{"127.0.0.0/8", "::1/128"}

// privateEdge is the TLS, PKI and server-level configuration rendered for private domains.
type privateEdge struct {
	loadFiles   []any
	policies    []any
	authorities map[string]any
	skip        []string
	fingerprint string
}

// empty reports whether no private-domain configuration needs to exist in Caddy.
func (p privateEdge) empty() bool {
	return len(p.loadFiles) == 0 && len(p.policies) == 0 && len(p.authorities) == 0 && len(p.skip) == 0
}

// validatePrivateEdge refuses edges that cannot enforce private-domain policies.
func validatePrivateEdge(o Options) error {
	// Without private domains every edge keeps its existing behavior.
	if len(o.PrivateDomains) == 0 {
		return nil
	}
	// Nginx modes neither render these certificates nor see real client addresses behind the gateway.
	if usesNginx(o.Proxy) {
		return model.Err("PRIVATE_DOMAIN_EDGE", "Private domains require Hostlier's Caddy edge; remove private from the server configuration or switch the proxy to caddy")
	}
	return nil
}

// privatePolicy finds the private policy governing a route hostname.
func (r *Runtime) privatePolicy(host string) (string, *model.PrivateDomain) {
	return config.PrivateDomainFor(host, r.options.PrivateDomains)
}

// gatePrivateHost applies private-domain CIDR restrictions to a single hostname route.
func (r *Runtime) gatePrivateHost(host string, route map[string]any) {
	if route == nil || len(r.options.PrivateDomains) == 0 {
		return
	}
	if _, policy := r.privatePolicy(host); policy != nil {
		gateRoute(route, policy.Allow)
	}
}

// gatePrivateRoute wraps a route that must only answer allowed networks.
// Internal listeners outside any private domain fail closed instead of becoming public.
func (r *Runtime) gatePrivateRoute(a appRecord, route map[string]any) {
	// Public-only installations render exactly the routes they always have.
	if route == nil {
		return
	}
	internal := a.Spec.Endpoint != nil && a.Spec.Endpoint.Exposure == model.ExposureInternal
	if len(r.options.PrivateDomains) == 0 && !internal {
		return
	}
	parsed, err := config.ParseRoute(a.Spec.Route, nil, "")
	// Unparseable routes were already rejected by the renderer.
	if err != nil {
		return
	}
	_, policy := r.privatePolicy(parsed.Hostname)
	switch {
	case policy != nil:
		gateRoute(route, policy.Allow)
	case internal:
		gateRoute(route, nil)
	}
}

// gateRoute rejects clients outside allow before any application handler runs.
func gateRoute(route map[string]any, allow []string) {
	ranges := append(append([]string{}, allow...), loopbackRanges...)
	deny := map[string]any{
		"match":    []any{map[string]any{"not": []any{map[string]any{"remote_ip": map[string]any{"ranges": ranges}}}}},
		"handle":   []any{map[string]any{"handler": "static_response", "status_code": 403, "body": "Forbidden", "close": true}},
		"terminal": true,
	}
	route["handle"] = []any{map[string]any{"handler": "subroute", "routes": []any{deny, map[string]any{"handle": route["handle"]}}}}
}

// renderPrivateEdge builds certificate configuration for every private domain serving at least one host.
func (r *Runtime) renderPrivateEdge(hosts []string) (privateEdge, error) {
	out := privateEdge{authorities: map[string]any{}}
	// Without private domains nothing is rendered and owned leftovers are removed.
	if len(r.options.PrivateDomains) == 0 {
		return out, nil
	}
	byDomain := map[string][]string{}
	seen := map[string]bool{}
	for _, host := range hosts {
		domain, policy := r.privatePolicy(host)
		if policy == nil || seen[host] {
			continue
		}
		seen[host] = true
		byDomain[domain] = append(byDomain[domain], host)
	}
	sum := sha256.New()
	domains := make([]string, 0, len(r.options.PrivateDomains))
	for domain := range r.options.PrivateDomains {
		domains = append(domains, domain)
	}
	sort.Strings(domains)
	for _, domain := range domains {
		policy := r.options.PrivateDomains[domain]
		subjects := byDomain[domain]
		sort.Strings(subjects)
		// Every referenced file participates in the reload fingerprint, including unused domains.
		if err := fingerprintFiles(sum, domain, policy.TLS); err != nil {
			return out, err
		}
		switch policy.TLS.Mode {
		case model.TLSFiles:
			// The certificate stays loaded so new routes under this domain are covered immediately.
			tags := make([]string, 0, 2+len(subjects))
			tags = append(tags, privateLoadTag, privateLoadTag+"-"+domain)
			for _, host := range subjects {
				tags = append(tags, privateSkipTagPrefix+host)
			}
			out.loadFiles = append(out.loadFiles, map[string]any{"certificate": policy.TLS.Certificate, "key": policy.TLS.Key, "tags": tags})
			// Never fall back to public ACME for a private host, even if the file stops covering it.
			out.skip = append(out.skip, subjects...)
		case model.TLSInternal:
			out.authorities[privateInternalCA] = map[string]any{"name": "Hostlier Private CA", "install_trust": false}
			out.policies = appendPolicy(out.policies, domain, subjects, map[string]any{"module": "internal", "ca": privateInternalCA})
		case model.TLSCA:
			id := privateCAID(domain)
			out.authorities[id] = map[string]any{
				"name":          "Hostlier " + domain,
				"install_trust": false,
				"root":          map[string]any{"certificate": policy.TLS.CA},
				"intermediate":  map[string]any{"certificate": policy.TLS.Certificate, "private_key": policy.TLS.Key},
			}
			out.policies = appendPolicy(out.policies, domain, subjects, map[string]any{"module": "internal", "ca": id})
		case model.TLSACME:
			issuer := map[string]any{"module": "acme", "ca": policy.TLS.Directory}
			// A private directory usually presents a certificate from the same private root.
			if policy.TLS.CA != "" {
				issuer["trusted_roots_pem_files"] = []string{policy.TLS.CA}
			}
			// The MAC key is read by Caddy at provisioning time and never copied into autosaved configuration.
			if policy.TLS.EAB != nil {
				issuer["external_account"] = map[string]any{"key_id": policy.TLS.EAB.KeyID, "mac_key": "{file." + policy.TLS.EAB.MACKeyFile + "}"}
			}
			out.policies = appendPolicy(out.policies, domain, subjects, issuer)
		}
	}
	sort.Strings(out.skip)
	rendered, _ := json.Marshal([]any{out.loadFiles, out.policies, out.authorities, out.skip})
	sum.Write(rendered)
	out.fingerprint = hex.EncodeToString(sum.Sum(nil))
	return out, nil
}

// appendPolicy adds one exact-subject automation policy when the domain currently serves hosts.
func appendPolicy(policies []any, domain string, subjects []string, issuer map[string]any) []any {
	// Caddy automation policies without subjects would become catch-all policies for public hosts.
	if len(subjects) == 0 {
		return policies
	}
	return append(policies, map[string]any{"@id": privatePolicyID + domain, "subjects": subjects, "issuers": []any{issuer}})
}

// privateCAID names the Caddy PKI authority backing an operator intermediate for one domain.
func privateCAID(domain string) string {
	return privateCAPrefix + strings.ReplaceAll(domain, ".", "-") + "-" + shortHash(domain)[:8]
}

// fingerprintFiles hashes every file a domain references so rotations trigger an edge reload.
func fingerprintFiles(sum io.Writer, domain string, t model.DomainTLS) error {
	paths := []string{t.Certificate, t.Key, t.CA}
	if t.EAB != nil {
		paths = append(paths, t.EAB.MACKeyFile)
	}
	for _, path := range paths {
		if path == "" {
			continue
		}
		data, err := readPrivateFile(path)
		// A missing or unreadable file must stop publication rather than silently drop the domain.
		if err != nil {
			return model.Err("PRIVATE_TLS", "Cannot read "+path+" for private domain "+domain)
		}
		io.WriteString(sum, path+"\x00")
		sum.Write(data)
	}
	return nil
}

// readPrivateFile reads one bounded regular file.
func readPrivateFile(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, model.Err("PRIVATE_TLS", "Not a regular file: "+path)
	}
	data, err := io.ReadAll(io.LimitReader(file, privateFileMaxSize+1))
	if err != nil || len(data) > privateFileMaxSize {
		return nil, model.Err("PRIVATE_TLS", "File too large: "+path)
	}
	return data, nil
}

// applyPrivateEdge merges owned private-domain configuration into Caddy, preserving everything else.
func applyPrivateEdge(configuration, server map[string]any, p privateEdge) {
	apps := object(configuration, "apps")
	prevSkip := previouslyOwnedSkipHosts(apps)
	applyPrivateTLS(apps, p)
	applyPrivatePKI(apps, p)
	applySkipCertificates(server, p.skip, prevSkip)
}

// applyPrivateTLS replaces owned load_files entries and automation policies in the tls app.
func applyPrivateTLS(apps map[string]any, p privateEdge) {
	tlsApp, exists := apps["tls"].(map[string]any)
	// Public-only installations never gain a tls app they did not have.
	if !exists && len(p.loadFiles) == 0 && len(p.policies) == 0 {
		return
	}
	if !exists {
		tlsApp = map[string]any{}
		apps["tls"] = tlsApp
	}
	certificates, _ := tlsApp["certificates"].(map[string]any)
	if certificates == nil {
		certificates = map[string]any{}
	}
	loadFiles := []any{}
	existing, _ := certificates["load_files"].([]any)
	for _, entry := range existing {
		if !ownedLoadFile(entry) {
			loadFiles = append(loadFiles, entry)
		}
	}
	loadFiles = append(loadFiles, p.loadFiles...)
	setOrDelete(certificates, "load_files", loadFiles)
	setOrDelete(tlsApp, "certificates", certificates)
	automation, _ := tlsApp["automation"].(map[string]any)
	if automation == nil {
		automation = map[string]any{}
	}
	// Owned exact-subject policies go first so they win over any operator catch-all.
	policies := append([]any{}, p.policies...)
	current, _ := automation["policies"].([]any)
	for _, policy := range current {
		if !ownedID(policy, privatePolicyID) {
			policies = append(policies, policy)
		}
	}
	setOrDelete(automation, "policies", policies)
	setOrDelete(tlsApp, "automation", automation)
	// Remove a tls app that only ever held owned entries.
	if len(tlsApp) == 0 {
		delete(apps, "tls")
	}
}

// applyPrivatePKI replaces owned certificate authorities in the pki app.
func applyPrivatePKI(apps map[string]any, p privateEdge) {
	pki, exists := apps["pki"].(map[string]any)
	if !exists && len(p.authorities) == 0 {
		return
	}
	if !exists {
		pki = map[string]any{}
		apps["pki"] = pki
	}
	authorities, _ := pki["certificate_authorities"].(map[string]any)
	if authorities == nil {
		authorities = map[string]any{}
	}
	for id := range authorities {
		if strings.HasPrefix(id, privateCAPrefix) || id == privateInternalCA {
			delete(authorities, id)
		}
	}
	for id, authority := range p.authorities {
		authorities[id] = authority
	}
	if len(authorities) == 0 {
		delete(pki, "certificate_authorities")
	} else {
		pki["certificate_authorities"] = authorities
	}
	if len(pki) == 0 {
		delete(apps, "pki")
	}
}

// previouslyOwnedSkipHosts extracts hostnames that prior private-domain renders added to skip_certificates.
func previouslyOwnedSkipHosts(apps map[string]any) map[string]bool {
	owned := map[string]bool{}
	tlsApp, _ := apps["tls"].(map[string]any)
	if tlsApp == nil {
		return owned
	}
	if certificates, _ := tlsApp["certificates"].(map[string]any); certificates != nil {
		if existing, _ := certificates["load_files"].([]any); len(existing) > 0 {
			for _, entry := range existing {
				if !ownedLoadFile(entry) {
					continue
				}
				m, _ := entry.(map[string]any)
				tags, _ := m["tags"].([]any)
				for _, raw := range tags {
					tag, _ := raw.(string)
					if host, ok := strings.CutPrefix(tag, privateSkipTagPrefix); ok && host != "" {
						owned[host] = true
					}
				}
			}
		}
	}
	if automation, _ := tlsApp["automation"].(map[string]any); automation != nil {
		if policies, _ := automation["policies"].([]any); len(policies) > 0 {
			for _, policy := range policies {
				if !ownedID(policy, privatePolicyID) {
					continue
				}
				m, _ := policy.(map[string]any)
				subjects, _ := m["subjects"].([]any)
				for _, raw := range subjects {
					if host, ok := raw.(string); ok && host != "" {
						owned[host] = true
					}
				}
			}
		}
	}
	return owned
}

// applySkipCertificates keeps file-backed private hosts out of automatic public certificate management
// while preserving any operator-configured skip_certificates entries.
func applySkipCertificates(server map[string]any, skip []string, prevOwned map[string]bool) {
	automatic, exists := server["automatic_https"].(map[string]any)
	if !exists && len(skip) == 0 {
		return
	}
	if !exists {
		automatic = map[string]any{}
	}
	nextOwned := make(map[string]bool, len(skip))
	for _, host := range skip {
		nextOwned[host] = true
	}
	merged := []string{}
	seen := map[string]bool{}
	if existing, _ := automatic["skip_certificates"].([]any); len(existing) > 0 {
		for _, raw := range existing {
			host, ok := raw.(string)
			if !ok || host == "" || prevOwned[host] || nextOwned[host] || seen[host] {
				continue
			}
			seen[host] = true
			merged = append(merged, host)
		}
	}
	for _, host := range skip {
		if !seen[host] {
			seen[host] = true
			merged = append(merged, host)
		}
	}
	if len(merged) == 0 {
		delete(automatic, "skip_certificates")
	} else {
		automatic["skip_certificates"] = merged
	}
	if len(automatic) == 0 {
		delete(server, "automatic_https")
	} else {
		server["automatic_https"] = automatic
	}
}

// ownedLoadFile identifies load_files entries rendered by private-domain configuration.
func ownedLoadFile(entry any) bool {
	m, _ := entry.(map[string]any)
	tags, _ := m["tags"].([]any)
	for _, tag := range tags {
		if tag == privateLoadTag {
			return true
		}
	}
	return false
}

// ownedID identifies objects whose Caddy @id carries an owned prefix.
func ownedID(value any, prefix string) bool {
	m, _ := value.(map[string]any)
	id, _ := m["@id"].(string)
	return strings.HasPrefix(id, prefix)
}

// setOrDelete keeps generated JSON free of empty owned containers.
func setOrDelete[T any](parent map[string]any, key string, value T) {
	switch v := any(value).(type) {
	case []any:
		if len(v) == 0 {
			delete(parent, key)
			return
		}
	case map[string]any:
		if len(v) == 0 {
			delete(parent, key)
			return
		}
	}
	parent[key] = value
}

// edgeHosts lists every hostname the owned server routes, for certificate subject selection.
func (r *Runtime) edgeHosts(apps []appRecord) []string {
	hosts := []string{}
	if r.options.Hostname != "" {
		hosts = append(hosts, strings.TrimSuffix(strings.ToLower(r.options.Hostname), "."))
	}
	for _, a := range apps {
		if parsed, err := config.ParseRoute(a.Spec.Route, nil, ""); err == nil {
			hosts = append(hosts, parsed.Hostname)
		}
	}
	return hosts
}

// privateFingerprint recomputes only the reload fingerprint for the current routes.
func (r *Runtime) privateFingerprint(s state) (string, error) {
	p, err := r.renderPrivateEdge(r.edgeHosts(expandedApplications(s)))
	return p.fingerprint, err
}

// ReconcilePrivateCertificates reloads the edge when private-domain config or certificate files change,
// or cleans up leftover Hostlier-owned private configuration after private domains are removed.
func (r *Runtime) ReconcilePrivateCertificates(ctx context.Context) (bool, error) {
	// Edges that do not use Caddy cannot hold private-domain configuration.
	if usesNginx(r.options.Proxy) {
		return false, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	s, err := r.read()
	if err != nil {
		return false, err
	}
	// When no private domains are configured, only reload if Caddy still carries owned private leftovers.
	if len(r.options.PrivateDomains) == 0 {
		hasOwned, err := r.caddyHasOwnedPrivateConfig(ctx)
		if err != nil || !hasOwned {
			return false, err
		}
		return true, r.caddy(ctx, s)
	}
	current, err := r.privateFingerprint(s)
	if err != nil {
		return false, err
	}
	r.edgeMu.Lock()
	unchanged := current == r.privateApplied
	r.edgeMu.Unlock()
	if unchanged {
		return false, nil
	}
	return true, r.caddy(ctx, s)
}

// caddyHasOwnedPrivateConfig reports whether Caddy's live config still contains Hostlier-owned private entries.
func (r *Runtime) caddyHasOwnedPrivateConfig(ctx context.Context) (bool, error) {
	r.edgeMu.Lock()
	data, err := request(ctx, r.web, "GET", r.options.CaddyAdmin+"/config/", nil, nil)
	r.edgeMu.Unlock()
	if err != nil {
		return false, err
	}
	configuration := map[string]any{}
	if string(data) == "null" || json.Unmarshal(data, &configuration) != nil {
		return false, nil
	}
	apps, _ := configuration["apps"].(map[string]any)
	if apps == nil {
		return false, nil
	}
	if tlsApp, _ := apps["tls"].(map[string]any); tlsApp != nil {
		if certs, _ := tlsApp["certificates"].(map[string]any); certs != nil {
			if files, _ := certs["load_files"].([]any); len(files) > 0 {
				for _, entry := range files {
					if ownedLoadFile(entry) {
						return true, nil
					}
				}
			}
		}
		if auto, _ := tlsApp["automation"].(map[string]any); auto != nil {
			if policies, _ := auto["policies"].([]any); len(policies) > 0 {
				for _, policy := range policies {
					if ownedID(policy, privatePolicyID) {
						return true, nil
					}
				}
			}
		}
	}
	if pki, _ := apps["pki"].(map[string]any); pki != nil {
		if authorities, _ := pki["certificate_authorities"].(map[string]any); authorities != nil {
			for id := range authorities {
				if strings.HasPrefix(id, privateCAPrefix) || id == privateInternalCA {
					return true, nil
				}
			}
		}
	}
	if httpApp, _ := apps["http"].(map[string]any); httpApp != nil {
		if servers, _ := httpApp["servers"].(map[string]any); servers != nil {
			if server, _ := servers["hostlier"].(map[string]any); server != nil {
				if routes, _ := server["routes"].([]any); len(routes) > 0 {
					for _, raw := range routes {
						if routeHasNonLoopbackGate(raw) {
							return true, nil
						}
					}
				}
			}
		}
	}
	return false, nil
}

// routeHasNonLoopbackGate reports whether a Hostlier application route still gates on non-loopback CIDRs.
func routeHasNonLoopbackGate(raw any) bool {
	route, _ := raw.(map[string]any)
	if route == nil || !ownedID(route, "hostlier-app-") {
		return false
	}
	handle, _ := route["handle"].([]any)
	if len(handle) != 1 {
		return false
	}
	sub, _ := handle[0].(map[string]any)
	routes, _ := sub["routes"].([]any)
	if len(routes) != 2 {
		return false
	}
	deny, _ := routes[0].(map[string]any)
	match, _ := deny["match"].([]any)
	if len(match) != 1 {
		return false
	}
	m, _ := match[0].(map[string]any)
	not, _ := m["not"].([]any)
	if len(not) != 1 {
		return false
	}
	n, _ := not[0].(map[string]any)
	remoteIP, _ := n["remote_ip"].(map[string]any)
	ranges, _ := remoteIP["ranges"].([]any)
	for _, entry := range ranges {
		cidr, _ := entry.(string)
		if cidr != "" && cidr != "127.0.0.0/8" && cidr != "::1/128" {
			return true
		}
	}
	return false
}

// ReconcilePrivateCertificates delegates file rotation to the shared Caddy edge.
func (k *K3s) ReconcilePrivateCertificates(ctx context.Context) (bool, error) {
	return k.base.ReconcilePrivateCertificates(ctx)
}

// edgeRoots returns the trust roots for verifying the edge certificate of host.
func (r *Runtime) edgeRoots(ctx context.Context, host string) (*x509.CertPool, bool, error) {
	_, policy := r.privatePolicy(host)
	if policy == nil {
		return nil, false, nil
	}
	roots, err := x509.SystemCertPool()
	if err != nil || roots == nil {
		roots = x509.NewCertPool()
	}
	var pemData []byte
	switch {
	case policy.TLS.Mode == model.TLSInternal:
		pemData, err = r.internalCARoot(ctx)
	case policy.TLS.CA != "":
		pemData, err = readPrivateFile(policy.TLS.CA)
	}
	if err != nil {
		return nil, true, err
	}
	// A files or acme domain without ca relies on the host trust store.
	if len(pemData) > 0 && !roots.AppendCertsFromPEM(pemData) {
		return nil, true, model.Err("PRIVATE_TLS", "Private domain root certificate is not valid PEM")
	}
	return roots, true, nil
}

// internalCARoot reads the Hostlier private CA root from the local Caddy administration API.
func (r *Runtime) internalCARoot(ctx context.Context) ([]byte, error) {
	data, err := request(ctx, r.web, "GET", r.options.CaddyAdmin+"/pki/ca/"+privateInternalCA, nil, nil)
	if err != nil {
		return nil, err
	}
	var ca struct {
		Root string `json:"root_certificate"`
	}
	if json.Unmarshal(data, &ca) != nil || ca.Root == "" {
		return nil, model.Err("PRIVATE_TLS", "Cannot read the Hostlier private CA root from Caddy")
	}
	return []byte(ca.Root), nil
}

// InternalCARoot exposes the private CA root so operators can install it on VPN clients.
func (r *Runtime) InternalCARoot(ctx context.Context) ([]byte, error) { return r.internalCARoot(ctx) }

// edgePort is the local HTTPS edge port; tests substitute an unprivileged listener.
func (r *Runtime) edgePort() string {
	if r.testEdgePort != "" {
		return r.testEdgePort
	}
	return "443"
}

// privateProbeClient verifies a private route through the local edge with the domain's trust roots.
// Private hostnames may not resolve on the server itself, and the loopback source passes the network gate.
func (r *Runtime) privateProbeClient(ctx context.Context, target string, base *http.Client) (*http.Client, bool, error) {
	parsed, err := url.Parse(target)
	if err != nil {
		return base, false, nil
	}
	roots, private, err := r.edgeRoots(ctx, parsed.Hostname())
	if !private || err != nil {
		return base, private, err
	}
	client := *base
	transport := &http.Transport{
		TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: parsed.Hostname()},
		DisableKeepAlives: true,
		ForceAttemptHTTP2: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, network, net.JoinHostPort(r.options.ProbeHost, r.edgePort()))
		},
	}
	client.Transport = transport
	return &client, true, nil
}
