package nginx

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
)

const defaultUpstreamKeepalive = 64

// upstreamPoolName produces a deterministic, directive-safe Nginx upstream block name for address.
func upstreamPoolName(address string) string {
	sum := sha256.Sum256([]byte(address))
	return "hostlier_up_" + hex.EncodeToString(sum[:6])
}

// isHTTPUpstreamRoute reports whether route proxies over HTTP/HTTPS rather than native gRPC.
func isHTTPUpstreamRoute(route Route) bool {
	// Zero-capacity routes return 503 directly without opening upstream sockets.
	if route.Unavailable || len(route.Upstreams) != 1 {
		return false
	}
	// Native gRPC locations use grpc_pass rather than HTTP upstream keepalive pools.
	if route.Project.Endpoint != nil {
		proto := route.Project.Endpoint.Protocol
		// Skip gRPC and grpcs routes from HTTP upstream pool generation.
		if proto == "grpc" || proto == "grpcs" {
			return false
		}
	}
	return true
}

// collectHTTPUpstreams gathers sorted unique validated HTTP/HTTPS backend addresses across routes.
func collectHTTPUpstreams(routes []Route) ([]string, error) {
	seen := map[string]bool{}
	addresses := []string{}
	// Inspect every active HTTP route once so shared backends reuse one keepalive pool.
	for _, route := range routes {
		// Skip unavailable and gRPC-only routes that do not use HTTP proxy_pass.
		if !isHTTPUpstreamRoute(route) {
			continue
		}
		addr := route.Upstreams[0]
		// Reject unsafe upstream addresses before emitting upstream blocks.
		if err := validUpstream(addr); err != nil {
			return nil, err
		}
		// Deduplicate backends shared across multiple path routes (such as idleGateway).
		if !seen[addr] {
			seen[addr] = true
			addresses = append(addresses, addr)
		}
	}
	sort.Strings(addresses)
	return addresses, nil
}

// renderUpstreamBlocks emits named keepalive upstream blocks for validated HTTP backends.
func renderUpstreamBlocks(addresses []string) string {
	var b strings.Builder
	// Keep one bounded keepalive pool per unique backend address in deterministic order.
	for _, addr := range addresses {
		fmt.Fprintf(&b, " upstream %s { server %s; keepalive %d; }\n", upstreamPoolName(addr), addr, defaultUpstreamKeepalive)
	}
	return b.String()
}

// rewriteUpstreamProxyPass rewrites HTTP and HTTPS proxy_pass directives to their keepalive upstream pool.
func rewriteUpstreamProxyPass(text string, addresses []string) string {
	// Replace exact scheme+address targets bounded by Nginx directive delimiters (; or /)
	// so port prefixes (e.g. :80 vs :8080) can never corrupt another upstream.
	for _, addr := range addresses {
		pool := upstreamPoolName(addr)
		for _, scheme := range []string{"http://", "https://"} {
			for _, suffix := range []string{";", "/"} {
				text = strings.ReplaceAll(text, "proxy_pass "+scheme+addr+suffix, "proxy_pass "+scheme+pool+suffix)
			}
		}
	}
	return text
}
