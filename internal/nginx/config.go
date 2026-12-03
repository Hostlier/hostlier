// Package nginx implements Hostlier's explicitly owned alternative HTTPS edge.
package nginx

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"hostlier/internal/config"
	"hostlier/internal/controledge"
	"hostlier/internal/model"
)

var (
	nginxVersionOnce  sync.Once
	nginxVersionCache string
	nginxVersion      = detectNginxVersion
)

// detectNginxVersion caches the installed Nginx version output for directive selection.
func detectNginxVersion() string {
	// Probe the local binary once per process so repeated renders do not spawn extra commands.
	nginxVersionOnce.Do(func() {
		output, err := exec.Command("nginx", "-v").CombinedOutput()
		// Fall back to the standard system binary when PATH omits /usr/sbin.
		if err != nil {
			output, _ = exec.Command("/usr/sbin/nginx", "-v").CombinedOutput()
		}
		nginxVersionCache = string(output)
	})
	return nginxVersionCache
}

// supportsHTTP2Directive reports whether the Nginx version output supports the 1.25.1+ http2 directive.
func supportsHTTP2Directive(version string) bool {
	match := regexp.MustCompile(`nginx/([0-9]+)\.([0-9]+)\.([0-9]+)`).FindStringSubmatch(version)
	// Default to the standalone http2 directive unless an older 1.24-era binary is detected.
	if len(match) != 4 {
		return true
	}
	major, _ := strconv.Atoi(match[1])
	minor, _ := strconv.Atoi(match[2])
	patch, _ := strconv.Atoi(match[3])
	return major > 1 || major == 1 && (minor > 25 || minor == 25 && patch >= 1)
}

// tlsServerHeader uses the standalone http2 directive on Nginx 1.25.1+ and the legacy listen parameter on 1.24.
func tlsServerHeader(address, host, cert string) string {
	// Nginx 1.25.1 deprecated "listen ... http2" in favor of "http2 on;".
	if supportsHTTP2Directive(nginxVersion()) {
		return fmt.Sprintf(" server { listen %s ssl; http2 on; server_name %s; ssl_certificate %s/fullchain.pem; ssl_certificate_key %s/privkey.pem; ssl_protocols TLSv1.2 TLSv1.3;\n", address, host, cert, cert)
	}
	return fmt.Sprintf(" server { listen %s ssl http2; server_name %s; ssl_certificate %s/fullchain.pem; ssl_certificate_key %s/privkey.pem; ssl_protocols TLSv1.2 TLSv1.3;\n", address, host, cert, cert)
}

// Route binds a validated project route to one or more private runtime endpoints.
type Route struct {
	Gateway     bool
	Project     model.Project
	Upstreams   []string
	Unavailable bool
	// Controller is the controller upstream that answers invite-only access checks.
	Controller string
}

// safePath prevents configuration or command injection through administrator paths.
func safePath(path string) bool { return regexp.MustCompile(`^/[A-Za-z0-9_./-]+$`).MatchString(path) }

// Render builds a standalone configuration with HTTP challenges and certificate-valid HTTPS.
func Render(o Options, controller, upstream string, routes []Route) ([]byte, error) {
	o = defaults(o)
	// Listener values cannot inject directives into the generated configuration.
	if !validListener(o.HTTPAddress) || !validListener(o.HTTPSAddress) {
		return nil, fmt.Errorf("invalid nginx listener")
	}
	// Trusting gateway metadata is safe only on explicitly private, separate backend listeners.
	if err := validateGatewayOptions(o); err != nil {
		return nil, err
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
	// A gateway backend has no public ACME, redirect or TLS listener.
	if o.Gateway {
		return gatewayPreamble(o)
	}
	return fmt.Sprintf("worker_processes auto;\npid %s/nginx.pid;\nerror_log stderr warn;\nevents { worker_connections 4096; }\nhttp {\n access_log off;\n map $http_upgrade $connection_upgrade { default upgrade; '' ''; }\n server { listen %s; server_name _; location ^~ /.well-known/acme-challenge/ { root %s; } location / { return 308 https://$host$request_uri; } }\n", o.Directory, o.HTTPAddress, o.ChallengeDirectory)
}

// Bootstrap creates the HTTP-only challenge server before the first certificate is available.
func Bootstrap(o Options) ([]byte, error) {
	o = defaults(o)
	// The gateway backend starts fail-closed before application routes are published.
	if o.Gateway {
		return gatewayBootstrap(o)
	}
	// Bootstrap paths follow the same restricted configuration grammar.
	if !safePath(o.Directory) || !safePath(o.ChallengeDirectory) || !validListener(o.HTTPAddress) {
		return nil, fmt.Errorf("unsafe nginx path")
	}
	return []byte(httpPreamble(o) + "}\n"), nil
}

// hostServer renders one host and rejects unsafe upstreams before nginx parses configuration.
func hostServer(o Options, host, controller, upstream string, routes []Route) (string, error) {
	cert := filepath.Join(o.CertificateDirectory, "live", host)
	text := tlsServerHeader(o.HTTPSAddress, host, cert)
	// Public transport terminates at the gateway; backend metadata is accepted only on loopback.
	if o.Gateway {
		text = gatewayHost(o, host)
	}
	// The reserved controller route also supports streamed events and upgraded requests.
	if host == controller {
		locations, err := controllerLocations(o, upstream)
		if err != nil {
			return "", err
		}
		return text + locations + " }\n", nil
	}
	// Order specific routes before their parent locations.
	sort.Slice(routes, func(i, j int) bool { return len(routes[i].Project.Route) > len(routes[j].Project.Route) })
	// Route declarations preserve segment boundaries and explicit scale-to-zero behavior.
	for _, route := range routes {
		route.Gateway = o.Gateway
		route.Controller = upstream
		location, err := renderRoute(route)
		// Stop activation when the required local operation fails.
		if err != nil {
			return "", err
		}
		text += location
	}
	// A root application already owns the fallback location.
	for _, route := range routes {
		parsed, _ := config.ParseRoute(route.Project.Route, nil, "")
		// Validate the selected edge ownership and configuration before proceeding.
		if parsed.Path == "/" {
			return text + " }\n", nil
		}
	}
	return text + " location / { return 404; }\n }\n", nil
}

// controllerLocations uses single vhost inheritance when the operator sets a limit.
func controllerLocations(o Options, upstream string) (string, error) {
	limit, err := controllerBodyLimit(o.ControllerBodyLimitFile)
	if err != nil {
		return "", err
	}
	location, err := proxyLocation("/", false, []string{upstream})
	if err != nil {
		return "", err
	}
	rpcLimit := ""
	if limit == "" {
		limit = "1m"
		artifact := strings.Replace(location, "location ^~ / {", `location ~ "^/v1/artifacts/[a-f0-9]{64}/chunks$" { client_max_body_size 2m;`, 1)
		planning := strings.Replace(location, "location ^~ / {", `location ~ "^/v1/(hosts/[^/]+/proxy/)?(plans|planning)$" { client_max_body_size 2m;`, 1)
		location = artifact + planning + strings.Replace(location, "location ^~ / {", "location / {", 1)
		// The protobuf envelope adds bytes to the largest 2 MiB JSON request.
		rpcLimit = " client_max_body_size 3m;"
	}
	rpc := fmt.Sprintf(" location ^~ %s {%s grpc_pass grpc://%s; grpc_set_header Host $host; grpc_read_timeout 600s; grpc_send_timeout 600s; }\n", controledge.RPCPrefix, rpcLimit, upstream)
	return " client_max_body_size " + limit + ";\n" + rpc + gatewayForwardedScheme(location, o.Gateway), nil
}

// controllerBodyLimit reads an optional integer MiB value from the operator's file.
func controllerBodyLimit(path string) (string, error) {
	if path == "" {
		path = "/etc/hostlier/nginx-controller-body-limit-mib"
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	// The largest representable value must fit a signed 64-bit byte count.
	limit, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 43)
	if err != nil {
		return "", fmt.Errorf("%s must contain a non-negative integer body limit in MiB", path)
	}
	if limit == 0 {
		return "0", nil
	}
	return strconv.FormatUint(limit, 10) + "m", nil
}

// renderRoute preserves exact typed protocol paths and independently matched descendants.
func renderRoute(route Route) (string, error) {
	parsed, err := config.ParseRoute(route.Project.Route, nil, "")
	// Canonical parsing supplies the validated host and path grammar.
	if err != nil {
		return "", err
	}
	// Gateway policies validate original client methods and protocol metadata before HTTP/1 bridging.
	if route.Gateway {
		if model.InviteOnly(route.Project) {
			return "", fmt.Errorf("invite-only access is not supported with the nginx gateway")
		}
		return renderGatewayRoute(route, parsed.Path)
	}
	// Policy endpoints generate exact allow locations and reserve the rest of their path scope.
	if model.HasTrafficPolicy(route.Project.Endpoint) {
		return trafficPolicyLocations(route, parsed.Path)
	}
	strip := route.Project.Proxy != nil && route.Project.Proxy.StripPrefix
	prefix, err := bareEndpointLocation(route, parsed.Path, strip)
	// Exact protocol paths and descendant prefixes must both render successfully.
	if err != nil {
		return "", err
	}
	// Zero-capacity applications reserve their route without waking workloads.
	if route.Unavailable {
		return prefix + fmt.Sprintf(" location ^~ %s { return 503; }\n", descendantPath(parsed.Path)), nil
	}
	location, err := endpointLocation(route.Project, parsed.Path, strip, route.Upstreams)
	if err != nil {
		return "", err
	}
	return inviteAccessLocations(route, parsed.Path, prefix+location)
}

// descendantPath appends a slash only for a non-root prefix.
func descendantPath(path string) string {
	// Validate the selected edge ownership and configuration before proceeding.
	if path == "/" {
		return path
	}
	return path + "/"
}

// proxyLocation renders buffered-off HTTP/1.1 proxying and an optional prefix rewrite.
func proxyLocation(path string, strip bool, upstreams []string) (string, error) {
	// An active route always requires an address validated as a private endpoint.
	if len(upstreams) != 1 {
		return "", fmt.Errorf("nginx route requires exactly one runtime service endpoint")
	}
	// Stop activation when the required local operation fails.
	if err := validUpstream(upstreams[0]); err != nil {
		return "", err
	}
	target := "http://" + upstreams[0]
	// A trailing URI slash asks nginx to strip the matched location prefix.
	if strip && path != "/" {
		target += "/"
	}
	return fmt.Sprintf(" location ^~ %s { proxy_pass %s; proxy_http_version 1.1; proxy_set_header Host $host; proxy_set_header X-Forwarded-Proto $scheme; proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for; proxy_set_header Upgrade $http_upgrade; proxy_set_header Connection $connection_upgrade; proxy_buffering off; proxy_request_buffering off; proxy_read_timeout 3600s; }\n", descendantPath(path), target), nil
}

// validUpstream confines proxy destinations to numeric local runtime endpoints.
func validUpstream(address string) error {
	host, port, err := net.SplitHostPort(address)
	// Reject directive metacharacters, unresolved names and missing service ports.
	if err != nil || net.ParseIP(host) == nil || !regexp.MustCompile(`^[0-9]{1,5}$`).MatchString(port) {
		return fmt.Errorf("invalid nginx upstream")
	}
	return nil
}

// validListener accepts only explicit numeric interface addresses and ports.
func validListener(value string) bool {
	return regexp.MustCompile(`^[0-9a-fA-F.:\[\]]+$`).MatchString(value)
}

// groupRoutes validates hostname ownership before creating per-host TLS servers.
func groupRoutes(controller string, routes []Route) (map[string][]Route, error) {
	groups := map[string][]Route{}
	// Group routes by host so path applications share the same certificate and server.
	for _, route := range routes {
		parsed, err := config.ParseRoute(route.Project.Route, nil, "")
		// Stop activation when the required local operation fails.
		if err != nil {
			return nil, err
		}
		groups[parsed.Hostname] = append(groups[parsed.Hostname], route)
	}
	// Keep the controller hostname distinct from application ownership.
	if controller != "" {
		// Validate the selected edge ownership and configuration before proceeding.
		if _, err := config.NormalizeDomain(controller); err != nil {
			return nil, err
		}
		// Validate the selected edge ownership and configuration before proceeding.
		if len(groups[controller]) > 0 {
			return nil, fmt.Errorf("application route conflicts with controller")
		}
		groups[controller] = nil
	}
	return groups, nil
}
