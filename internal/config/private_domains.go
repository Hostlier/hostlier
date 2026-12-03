package config

import (
	"net"
	"net/netip"
	"net/url"
	"path/filepath"
	"sort"
	"strings"

	"hostlier/internal/model"
)

// maxPrivateAllow bounds per-domain network allowlists so edge configuration stays reviewable.
const maxPrivateAllow = 64

// validatePrivateDomains normalizes private-domain policies against the already normalized domain allowlist.
func validatePrivateDomains(domains []string, private map[string]model.PrivateDomain) (map[string]model.PrivateDomain, error) {
	// Absent private policies keep the original public-only server behavior.
	if len(private) == 0 {
		return nil, nil
	}
	configured := map[string]bool{}
	for _, domain := range domains {
		configured[domain] = true
	}
	out := make(map[string]model.PrivateDomain, len(private))
	// Validate keys in sorted order so the first reported error is deterministic.
	for _, raw := range sortedKeys(private) {
		host, err := NormalizeDomain(raw)
		// Private keys follow the same hostname rules as the domain allowlist.
		if err != nil {
			return nil, invalid("private: " + err.Error())
		}
		// A private policy cannot authorize a domain the server does not serve.
		if !configured[host] {
			return nil, invalid("private." + host + " must also be listed in domains")
		}
		// Case aliases cannot declare two policies for one domain.
		if _, exists := out[host]; exists {
			return nil, invalid("Duplicate private domain " + host)
		}
		policy, err := validatePrivateDomain(host, private[raw])
		// Report the offending domain with the specific field error.
		if err != nil {
			return nil, err
		}
		out[host] = policy
	}
	// A public domain nested inside a private zone would silently publish part of that zone.
	for _, domain := range domains {
		parent, _ := PrivateDomainFor(domain, out)
		// Only plain domains strictly inside a private zone are ambiguous.
		if parent != "" && parent != domain {
			if _, private := out[domain]; !private {
				return nil, invalid("Domain " + domain + " is inside private domain " + parent + "; declare it under private as well")
			}
		}
	}
	return out, nil
}

// validatePrivateDomain checks one private policy's network allowlist and certificate source.
func validatePrivateDomain(host string, p model.PrivateDomain) (model.PrivateDomain, error) {
	field := "private." + host
	// An empty allowlist would make every route under the domain unreachable.
	if len(p.Allow) == 0 || len(p.Allow) > maxPrivateAllow {
		return p, invalid(field + ".allow must list 1 to 64 networks")
	}
	allow := make([]string, 0, len(p.Allow))
	seen := map[string]bool{}
	// Canonicalize every network so equivalent spellings render identically.
	for _, entry := range p.Allow {
		prefix, err := parseAllow(entry)
		if err != nil {
			return p, invalid(field + ".allow: " + err.Error())
		}
		// Duplicate networks add nothing and usually indicate a typo.
		if seen[prefix] {
			continue
		}
		seen[prefix] = true
		allow = append(allow, prefix)
	}
	p.Allow = allow
	tls, err := validateDomainTLS(field+".tls", p.TLS)
	if err != nil {
		return p, err
	}
	p.TLS = tls
	return p, nil
}

// parseAllow accepts a CIDR or single address and rejects allow-everything networks.
func parseAllow(value string) (string, error) {
	value = strings.TrimSpace(value)
	var prefix netip.Prefix
	// Bare addresses become single-host networks.
	if addr, err := netip.ParseAddr(value); err == nil {
		// Zone-scoped link-local addresses cannot be matched reliably by the edge.
		if addr.Zone() != "" {
			return "", model.Err("INVALID_CONFIG", "invalid network "+value)
		}
		prefix = netip.PrefixFrom(addr.Unmap(), addr.Unmap().BitLen())
	} else {
		parsed, perr := netip.ParsePrefix(value)
		// Hostnames and malformed networks cannot be enforced at the edge.
		if perr != nil {
			return "", model.Err("INVALID_CONFIG", "invalid network "+value)
		}
		prefix = netip.PrefixFrom(parsed.Addr().Unmap(), parsed.Bits())
		// Normalize host bits so 10.1.2.3/8 renders as 10.0.0.0/8.
		if parsed.Addr().Is4In6() {
			prefix = netip.PrefixFrom(parsed.Addr().Unmap(), parsed.Bits()-96)
		}
		prefix = prefix.Masked()
	}
	// Out-of-range prefix lengths produce an invalid prefix.
	if !prefix.IsValid() {
		return "", model.Err("INVALID_CONFIG", "invalid network "+value)
	}
	// Allowing every address is a public domain with extra steps.
	if prefix.Bits() == 0 {
		return "", model.Err("INVALID_CONFIG", value+" allows every address; use a public domain instead")
	}
	return prefix.String(), nil
}

// validateDomainTLS enforces each certificate mode's required and forbidden fields.
func validateDomainTLS(field string, t model.DomainTLS) (model.DomainTLS, error) {
	t.Mode = strings.TrimSpace(t.Mode)
	paths := map[string]*string{"certificate": &t.Certificate, "key": &t.Key, "ca": &t.CA}
	// Every supplied path must be an unambiguous absolute file path without placeholders.
	for name, value := range paths {
		if *value == "" {
			continue
		}
		clean, err := privatePath(*value)
		if err != nil {
			return t, invalid(field + "." + name + ": " + err.Error())
		}
		*value = clean
	}
	need := func(name, value string) error {
		// Required fields are reported by their YAML name.
		if value == "" {
			return invalid(field + "." + name + " is required for mode " + t.Mode)
		}
		return nil
	}
	forbid := func(names ...string) error {
		values := map[string]bool{"certificate": t.Certificate != "", "key": t.Key != "", "ca": t.CA != "", "directory": t.Directory != "", "eab": t.EAB != nil}
		// Unused fields are rejected so a mistyped mode cannot silently ignore operator intent.
		for _, name := range names {
			if values[name] {
				return invalid(field + "." + name + " is not used by mode " + t.Mode)
			}
		}
		return nil
	}
	switch t.Mode {
	case model.TLSFiles:
		if err := firstError(need("certificate", t.Certificate), need("key", t.Key), forbid("directory", "eab")); err != nil {
			return t, err
		}
	case model.TLSInternal:
		if err := forbid("certificate", "key", "ca", "directory", "eab"); err != nil {
			return t, err
		}
	case model.TLSCA:
		if err := firstError(need("certificate", t.Certificate), need("key", t.Key), need("ca", t.CA), forbid("directory", "eab")); err != nil {
			return t, err
		}
	case model.TLSACME:
		if err := firstError(need("directory", t.Directory), forbid("certificate", "key")); err != nil {
			return t, err
		}
		directory, err := acmeDirectory(t.Directory)
		if err != nil {
			return t, invalid(field + ".directory: " + err.Error())
		}
		t.Directory = directory
		// External account binding is optional, but both halves are required once declared.
		if t.EAB != nil {
			eab := *t.EAB
			eab.KeyID = strings.TrimSpace(eab.KeyID)
			// Caddy expands placeholders in the key ID, so braces could read arbitrary files.
			if eab.KeyID == "" || len(eab.KeyID) > 256 || strings.ContainsAny(eab.KeyID, "{}\r\n\t ") {
				return t, invalid(field + ".eab.keyId must be a non-empty ASCII identifier")
			}
			clean, err := privatePath(eab.MACKeyFile)
			if err != nil {
				return t, invalid(field + ".eab.macKeyFile: " + err.Error())
			}
			eab.MACKeyFile = clean
			t.EAB = &eab
		}
	case "":
		return t, invalid(field + ".mode is required: files, internal, ca or acme")
	default:
		return t, invalid(field + ".mode must be files, internal, ca or acme")
	}
	return t, nil
}

// privatePath accepts absolute clean paths that cannot be interpreted as Caddy placeholders.
func privatePath(value string) (string, error) {
	// Relative paths would depend on the edge process working directory.
	if !filepath.IsAbs(value) || filepath.Clean(value) != value || len(value) > 1024 {
		return "", model.Err("INVALID_CONFIG", "must be a clean absolute path")
	}
	// Braces are Caddy placeholder syntax and control characters are never valid file names here.
	if strings.ContainsAny(value, "{}\r\n\t") {
		return "", model.Err("INVALID_CONFIG", "must not contain braces or control characters")
	}
	return value, nil
}

// acmeDirectory accepts only an HTTPS directory URL without credentials or placeholders.
func acmeDirectory(value string) (string, error) {
	value = strings.TrimSpace(value)
	parsed, err := url.Parse(value)
	// ACME account keys and orders must never travel over cleartext.
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" || parsed.RawQuery != "" {
		return "", model.Err("INVALID_CONFIG", "must be an https URL without credentials, query or fragment")
	}
	// Caddy expands placeholders in the CA URL.
	if strings.ContainsAny(value, "{}") || len(value) > 2048 {
		return "", model.Err("INVALID_CONFIG", "must not contain braces")
	}
	// Literal addresses are fine; hostnames must still be syntactically valid.
	if net.ParseIP(parsed.Hostname()) == nil {
		if _, err := NormalizeDomain(parsed.Hostname()); err != nil && !strings.EqualFold(parsed.Hostname(), "localhost") {
			return "", model.Err("INVALID_CONFIG", "has an invalid hostname")
		}
	}
	return value, nil
}

// PrivateDomainFor returns the most specific private domain containing host, if any.
func PrivateDomainFor(host string, private map[string]model.PrivateDomain) (string, *model.PrivateDomain) {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	best := ""
	// Longest suffix wins so a nested private zone can carry its own policy.
	for domain := range private {
		if (host == domain || strings.HasSuffix(host, "."+domain)) && len(domain) > len(best) {
			best = domain
		}
	}
	if best == "" {
		return "", nil
	}
	policy := private[best]
	return best, &policy
}

// sortedKeys gives deterministic iteration over private-domain policies.
func sortedKeys(m map[string]model.PrivateDomain) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// firstError returns the first non-nil validation failure in declaration order.
func firstError(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
