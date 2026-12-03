package nginx

// Render builds a complete standalone configuration so route-rendering tests can exercise the
// same hostServer/renderRoute code the nginx-existing include uses, and nginx -t can parse it.

import (
	"fmt"
	"sort"
	"strings"
	"testing"
)

func Render(o Options, controller, upstream string, routes []Route) ([]byte, error) {
	o = defaults(o)
	// Listener values cannot inject directives into the generated configuration.
	if !validListener(o.HTTPAddress) || !validListener(o.HTTPSAddress) {
		return nil, fmt.Errorf("invalid nginx listener")
	}
	// All interpolated paths belong to the explicitly selected standalone edge.
	for _, path := range []string{o.Directory, o.CertificateDirectory, o.ChallengeDirectory} {
		// Validate the selected edge ownership and configuration before proceeding.
		if !safePath(path) {
			return nil, fmt.Errorf("unsafe nginx path")
		}
	}
	groups, err := groupRoutes(controller, routes)
	// Canonical grouping must succeed before rendering any configuration.
	if err != nil {
		return nil, err
	}

	upstreams, err := collectHTTPUpstreams(routes)
	// Reject invalid HTTP backend addresses before rendering upstream pools.
	if err != nil {
		return nil, err
	}
	servers, err := renderHostServers(o, controller, upstream, groups, upstreams)
	// Stop activation when any host server fails validation.
	if err != nil {
		return nil, err
	}
	return []byte(httpPreamble(o) + renderUpstreamBlocks(upstreams) + servers + "}\n"), nil
}

// renderHostServers renders all validated host TLS servers in deterministic hostname order.
func renderHostServers(o Options, controller, upstream string, groups map[string][]Route, upstreams []string) (string, error) {
	hosts := make([]string, 0, len(groups))
	// Stable host order makes reviewed configuration reproducible.
	for host := range groups {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)
	var body strings.Builder
	// Each host receives its own complete TLS server and owned locations.
	for _, host := range hosts {
		text, err := hostServer(o, host, controller, upstream, groups[host])
		// Stop activation when the required local operation fails.
		if err != nil {
			return "", err
		}
		// Route application HTTP traffic through keepalive upstream pools while leaving controller locations direct.
		if host != controller {
			text = rewriteUpstreamProxyPass(text, upstreams)
		}
		body.WriteString(text)
	}
	return body.String(), nil
}

// httpPreamble renders process settings and a shared ACME challenge/HTTPS redirect listener.
func httpPreamble(o Options) string {
	return fmt.Sprintf("worker_processes auto;\npid %s/nginx.pid;\nerror_log stderr warn;\nevents { worker_connections 4096; }\nhttp {\n access_log off;\n map $http_upgrade $connection_upgrade { default upgrade; '' ''; }\n server { listen %s; server_name _; location ^~ /.well-known/acme-challenge/ { root %s; } location / { return 308 https://$host$request_uri; } }\n", o.Directory, o.HTTPAddress, o.ChallengeDirectory)
}

// withNginxVersion overrides the detected Nginx release string for one test.
func withNginxVersion(t *testing.T, version string) {
	t.Helper()
	previous := nginxVersion
	nginxVersion = func() string { return version }
	t.Cleanup(func() { nginxVersion = previous })
}
