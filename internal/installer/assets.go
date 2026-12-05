package installer

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"

	"hostlier/internal/config"
	"hostlier/internal/controledge"
	"hostlier/internal/fleet"
	"hostlier/internal/model"
)

// Assets groups generated configuration files for one reviewed installation.
type Assets struct {
	Service, Logrotate, Config, Caddy, CaddyService, CaddyUnit                           string
	Nginx, NginxService, NginxRenewalService, NginxRenewalTimer, NginxCertificateService string
}

// InstallationAssets renders controller, Caddy and rotation files from validated options.
func InstallationAssets(o Options) (Assets, error) {
	o = defaults(o)
	// Validate executable separation and systemd paths before rendering service assets.
	if err := validateInstallationPaths(o); err != nil {
		return Assets{}, err
	}
	// Require a hostname safe for the generated private reverse-proxy route.
	if _, e := config.NormalizeDomain(o.ControllerHostname); e != nil {
		return Assets{}, e
	}
	fleetArgs := ""
	// An optional fleet pin is supplied only to controllers explicitly enrolled to a master.
	if o.MasterFingerprint != "" {
		// The exact fingerprint is safe for literal systemd interpolation.
		if !fleet.ValidPin(o.MasterFingerprint) {
			return Assets{}, model.Err("INVALID_HOST", "Master fingerprint must be an exact SHA-256 certificate fingerprint")
		}
		fleetArgs = " --master-fingerprint " + o.MasterFingerprint
		if o.MasterURL != "" {
			if !fleet.ValidURL(o.MasterURL) {
				return Assets{}, model.Err("INVALID_HOST", "Master URL must be a fleet HTTPS origin")
			}
			fleetArgs += " --master-url " + o.MasterURL
		}
	} else if o.MasterURL != "" {
		return Assets{}, model.Err("INVALID_HOST", "Master URL requires a fingerprint")
	}
	a := Assets{Service: fmt.Sprintf(`[Unit]
Description=Hostlier controller
After=network-online.target k3s.service caddy.service
Wants=network-online.target
Requires=k3s.service
StartLimitIntervalSec=60
StartLimitBurst=10

[Service]
Type=simple
User=root
UMask=0077
ExecStart=%s run --state-dir %s --config %s --socket /run/hostlier/controller.sock --host 127.0.0.1 --port 7463%s --hostname %s --runtime %s --log-path /var/log/hostlier/hostlier.log
Restart=on-failure
RestartSec=5
RuntimeDirectory=hostlier
RuntimeDirectoryMode=0700
NoNewPrivileges=true
PrivateTmp=true
ProtectHome=true

[Install]
WantedBy=multi-user.target
`, o.Executable, o.StateDir, o.ConfigPath, fleetArgs, o.ControllerHostname, o.Runtime), Logrotate: `/var/log/hostlier/hostlier.log {
 daily
 rotate 7
 size 10M
 missingok
 notifempty
 compress
 delaycompress
 copytruncate
 create 0600 root root
}
`, Config: "version: 1\ndomains:\n  - " + o.Domain + "\n", CaddyService: fmt.Sprintf(`[Service]
Environment=GODEBUG=http2xconnect=1
ExecStart=
ExecStart=%s run --resume --environ --config /etc/hostlier/caddy.json
ExecReload=
ExecReload=%s reload --config /var/lib/caddy/.config/caddy/autosave.json
ReadWritePaths=/var/lib/caddy
`, model.CaddyBinaryPath, model.CaddyBinaryPath), CaddyUnit: caddyUnit()}
	var loginError error
	a, loginError = dockerLoginAssets(o, a)
	// A login source must be safe before emitting any service unit.
	if loginError != nil {
		return Assets{}, loginError
	}
	ordinary, rpc := "127.0.0.1:7463", "127.0.0.1:7463"
	caddy := map[string]any{"admin": map[string]any{"listen": "127.0.0.1:2019"}, "apps": map[string]any{"http": map[string]any{"servers": map[string]any{"hostlier": map[string]any{"listen": []string{":443"}, "routes": []any{controledge.CaddyRoute(o.ControllerHostname, ordinary, rpc)}}}}}}
	data, e := json.MarshalIndent(caddy, "", "  ")
	a.Caddy = string(data)
	return installationProxyAssets(o, a, e)
}

// caddyUnit is the Hostlier-owned Caddy service. It mirrors the upstream Caddy
// package unit so that earlier Ubuntu installs, whose package unit it shadows,
// keep the same account, state directory and capabilities.
func caddyUnit() string {
	return fmt.Sprintf(`[Unit]
Description=Caddy (Hostlier edge)
Documentation=https://caddyserver.com/docs/
After=network.target network-online.target
Requires=network-online.target

[Service]
Type=notify
User=caddy
Group=caddy
Environment=XDG_CONFIG_HOME=/var/lib/caddy/.config XDG_DATA_HOME=/var/lib/caddy/.local/share
StateDirectory=caddy
ExecStart=%s run --resume --environ --config /etc/hostlier/caddy.json
ExecReload=%s reload --config /var/lib/caddy/.config/caddy/autosave.json
TimeoutStopSec=5s
LimitNOFILE=1048576
LimitNPROC=512
PrivateTmp=true
ProtectSystem=full
AmbientCapabilities=CAP_NET_ADMIN CAP_NET_BIND_SERVICE

[Install]
WantedBy=multi-user.target
`, model.CaddyBinaryPath, model.CaddyBinaryPath)
}

// installationProxyAssets chooses the independently reviewed edge configuration.
func installationProxyAssets(o Options, a Assets, caddyError error) (Assets, error) {
	switch o.Proxy { // Runtime choice does not imply a different edge.
	case "nginx-existing": // Coexistence uses the operator's running service.
		return sharedNginxAssets(o, a)
	case "caddy": // The direct Caddy renderer uses the assets already generated above.
		return a, caddyError
	default: // An unknown proxy selection cannot produce an installation preview.
		return Assets{}, supportedProxyError()
	}
}

// validateInstallationPaths protects the controller destination and literal systemd arguments.
func validateInstallationPaths(o Options) error {
	// A controller must not replace a separately installed client executable.
	if filepath.Base(o.Executable) == "hostlier" {
		return model.Err("INSTALL_PATH", "Controller executable cannot replace the hostlier CLI")
	}
	// Validate all paths interpolated into unit files.
	for _, path := range []string{o.Executable, o.StateDir, o.ConfigPath} {
		// Exclude whitespace and metacharacters that could change systemd argument interpretation.
		if !regexp.MustCompile(`^/[A-Za-z0-9_./-]+$`).MatchString(path) {
			return model.Err("INSTALL_PATH", "Installation paths must be absolute without whitespace")
		}
	}
	return nil
}

// supportedProxyError names the remaining proxies and steers removed Nginx modes to nginx-existing.
func supportedProxyError() error {
	return model.Err("PROXY", "Supported proxies are caddy and nginx-existing; the nginx and nginx-gateway modes were removed")
}
