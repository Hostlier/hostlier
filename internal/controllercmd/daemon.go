package controllercmd

import (
	"context"
	"encoding/json"
	"fmt"
	"hostlier/internal/appaccess"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"hostlier/internal/config"
	"hostlier/internal/controller"
	"hostlier/internal/emailauth"
	"hostlier/internal/fleet"
	"hostlier/internal/model"
	edge "hostlier/internal/nginx"
	"hostlier/internal/recovery"
	"hostlier/internal/resourceclient"
	runtimes "hostlier/internal/runtime"
	"hostlier/internal/sshaccess"
)

// runController loads runtime and server settings before listening until shutdown.
func (s *session) runController() error {
	if s.flags["mode"] == controller.ControlPlaneMode {
		return s.runControlPlane()
	}
	if s.flags["tls-cert"] != "" || s.flags["tls-key"] != "" || s.flags["fleet-address"] != "" {
		return model.Err("CONTROLLER_MODE", "TLS and fleet address overrides require --mode control-plane")
	}
	if s.flags["mode"] == "memory" {
		return s.runMemoryController()
	}
	if s.flags["mode"] != "" && s.flags["mode"] != "compute" {
		return model.Err("CONTROLLER_MODE", "Mode must be compute, memory or control-plane")
	}
	var e error

	stateDir := defaultValue(s.flags["state-dir"], "/var/lib/hostlier")
	configPath := defaultValue(s.flags["config"], "/etc/hostlier/config.yaml")
	cfg, e := config.ReadServer(configPath)
	// Stop when server configuration cannot be loaded and validated.
	if e != nil {
		return e
	}
	settings, e := s.controllerSettings(stateDir)
	// Stop daemon startup when configuration or dependencies are unavailable.
	if e != nil {
		return e
	}
	runtime, hostname, host, port := settings.runtime, settings.hostname, settings.host, settings.port
	adapter, e := controllerRuntime(runtimes.Options{Proxy: settings.proxy, Type: runtime, StateDir: stateDir, Hostname: hostname, ControllerUpstream: fmt.Sprintf("%s:%d", host, port), PrivateDomains: cfg.Private})
	// Stop startup when the selected runtime or controller cannot be constructed.
	if e != nil {
		return e
	}
	logPath := defaultValue(s.flags["log-path"], "/var/log/hostlier/hostlier.log")
	manager, managerError := resourceclient.New(resourceclient.Options{Type: runtime, StateDir: stateDir})
	// Stop startup when the selected runtime or controller cannot be constructed.
	if managerError != nil {
		return managerError
	}
	emailEnrollment, e := s.controllerEmail(hostname)
	if e != nil {
		return e
	}
	appAccess, e := s.appAccessSettings(stateDir)
	if e != nil {
		return e
	}
	destinations, e := s.loadRecoveryDestinations()
	if e != nil {
		return e
	}
	server, e := controller.New(controller.Options{SSHAccess: &sshaccess.Provider{StateDir: stateDir}, Maintenance: newServerMaintenance(stateDir, configPath), TunnelDomain: s.flags["tunnel-domain"], TunnelURL: s.flags["tunnel-url"], ManagedCollector: true, CollectorEndpoint: os.Getenv("HOSTLIER_COLLECTOR_URL"), CollectorCAFile: os.Getenv("HOSTLIER_CA_FILE"), RecoveryDestinations: destinations, EmailEnrollment: emailEnrollment, AppAccess: appAccess, StateDir: stateDir, Config: cfg, ConfigPath: configPath, Runtime: adapter, Hostname: hostname, LogPath: logPath, ResourceManager: manager})
	// Stop startup when the selected runtime or controller cannot be constructed.
	if e != nil {
		return e
	}
	runtimes.SetIdleAuthResolver(adapter, server.ResolveFunctionAuthSecret)
	closeIdle, err := runtimes.StartIdleGateway(s.ctx, adapter)
	// Never accept public traffic with an unrestorable idle route.
	if err != nil {
		server.Close(context.Background())
		return err
	}
	defer closeIdle()
	return s.serveInstalledController(server, host, port)
}

// serveInstalledController owns the daemon listeners until the command is cancelled.
func (s *session) serveInstalledController(server *controller.Controller, host string, port int) error {
	socket := defaultValue(s.flags["socket"], "/run/hostlier/controller.sock")
	fleetAddress := ":" + fleet.Port
	if s.flags["mode"] == "memory" {
		fleetAddress = ""
	}
	return s.serveController(server, controller.ListenOptions{MasterURL: s.flags["master-url"], FleetAddress: fleetAddress, MasterFingerprint: s.flags["master-fingerprint"], SocketPath: socket, Host: host, Port: port, TCP: true, ControllerFingerprint: s.flags["controller-fingerprint"]})
}

func (s *session) serveController(server *controller.Controller, listeners controller.ListenOptions) error {
	// Abort startup when the configured listener cannot be opened.
	if e := server.Listen(listeners); e != nil {
		server.Close(context.Background())
		return e
	}
	if e := s.printAgentIdentity(server); e != nil {
		server.Close(context.Background())
		return e
	}
	s.print(map[string]bool{"running": true})
	<-s.ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return server.Close(shutdown)
}

// installedController abstracts listener startup and shutdown for the installed daemon.
type installedController struct{ Runtime, Hostname, ControllerHostname, Proxy string }

// controllerSettings groups validated daemon configuration and runtime dependencies.
type controllerSettings struct {
	runtime, hostname, host, proxy string
	port                           int
}

// controllerSettings validates server configuration and builds runtime dependencies.
func (s *session) controllerSettings(stateDir string) (controllerSettings, error) {
	var installed installedController
	// Reuse recorded installation settings when the installation manifest is readable.
	if data, e := os.ReadFile(filepath.Join(stateDir, "installation.json")); e == nil {
		json.Unmarshal(data, &installed)
	}
	runtime, err := s.selectedRuntime(installed.Runtime)
	if err != nil {
		return controllerSettings{}, err
	}
	hostname := defaultValue(s.flags["hostname"], defaultValue(s.flags["controller-hostname"], defaultValue(installed.ControllerHostname, installed.Hostname)))
	host := defaultValue(s.flags["host"], "127.0.0.1")
	// Only a fleet agent with an explicit valid peer pin may bind outside loopback.
	if !allowedControllerBind(host, s.flags["controller-fingerprint"]) {
		return controllerSettings{}, model.Err("LISTENER", "Controller must bind loopback behind the selected reverse proxy")
	}
	port, err := controllerPort(s.flags["port"])
	if err != nil {
		return controllerSettings{}, err
	}
	proxy, err := s.selectedProxy(installed.Proxy)
	// Reject unsupported edge selections before constructing the runtime.
	if err != nil {
		return controllerSettings{}, err
	}

	settings := controllerSettings{runtime: runtime, hostname: hostname, host: host, proxy: proxy, port: port}
	if s.flags["mode"] == "memory" {
		return settings, nil
	}
	return settings, upgradeInstalledNginxEdge(s.ctx, stateDir, settings)
}

func controllerPort(value string) (int, error) {
	if value == "" {
		return 7463, nil
	}
	port, err := strconv.Atoi(value)
	if err != nil || port < 1 || port > 65535 {
		return 0, model.Err("PORT", "Invalid controller port")
	}
	return port, nil
}

// selectedRuntime requires k3s and rejects removed Docker configurations explicitly.
func (s *session) selectedRuntime(installed string) (string, error) {
	runtime := defaultValue(s.flags["runtime"], defaultValue(installed, "k3s"))
	if runtime == "docker" {
		return "", model.Err("UNSUPPORTED_RUNTIME", "Docker runtime was removed; migrate existing Docker servers to k3s on v0.1.17 before upgrading")
	}
	if runtime != "k3s" {
		return "", model.Err("UNSUPPORTED_RUNTIME", "Supported runtime is k3s")
	}
	return runtime, nil
}

// selectedProxy preserves the installation selection unless an explicit reviewed proxy was requested.
func (s *session) selectedProxy(installed string) (string, error) {
	proxy := defaultValue(s.flags["proxy"], defaultValue(installed, "caddy"))
	// Only the two supported reverse proxies may own the public edge.
	if proxy == "nginx" || proxy == "nginx-gateway" {
		return "", model.Err("PROXY", "The "+proxy+" proxy mode was removed; reinstall with --proxy nginx-existing or caddy")
	}
	if proxy != "caddy" && proxy != "nginx-existing" {
		return "", model.Err("PROXY", "Supported proxies are caddy and nginx-existing")
	}
	return proxy, nil
}

// printAgentIdentity publishes only the host certificate pin needed for trusted enrollment.
func (s *session) printAgentIdentity(server *controller.Controller) error {
	if s.command == "agent" {
		pin, err := server.FleetFingerprint()
		if err != nil {
			return err
		}
		s.print(map[string]string{"hostFingerprint": pin})
	}
	return nil
}

// loadRecoveryDestinations keeps independently recoverable encryption keys in owner-only operator files.
func (s *session) loadRecoveryDestinations() (map[string]*recovery.Destination, error) {
	path := defaultValue(s.flags["data-config"], os.Getenv("HOSTLIER_DATA_CONFIG"))
	if path == "" {
		return nil, nil
	}
	return recovery.Load(path)
}

// controllerEmail loads optional enrollment transport without weakening recovery startup validation.
func (s *session) controllerEmail(hostname string) (*emailauth.Service, error) {
	path := defaultValue(s.flags["auth-config"], os.Getenv("HOSTLIER_AUTH_CONFIG"))
	if path == "" {
		return nil, nil
	}
	return emailauth.Load(path, hostname)
}

// appAccessSettings loads app-access.yaml from an explicit path, or from the installed default
// only on installed controllers so a developer machine never picks up /etc by accident.
func (s *session) appAccessSettings(stateDir string) (*appaccess.Settings, error) {
	path := defaultValue(s.flags["app-access-config"], os.Getenv("HOSTLIER_APP_ACCESS_CONFIG"))
	if path == "" && stateDir == "/var/lib/hostlier" {
		path = appaccess.DefaultConfigPath
	}
	if path == "" {
		return nil, nil
	}
	return appaccess.LoadSettings(path)
}

// allowedControllerBind permits remote binding only when the listener will enforce a fleet peer pin.
func allowedControllerBind(host, pin string) bool {
	return fleet.ValidPin(pin) || host == "127.0.0.1" || host == "::1" || host == "localhost"
}

// upgradeInstalledNginxEdge refreshes an existing owned Nginx configuration on daemon startup.
func upgradeInstalledNginxEdge(ctx context.Context, stateDir string, settings controllerSettings) error {
	// Only the installed host daemon manages system Nginx paths in /etc.
	if stateDir != "/var/lib/hostlier" {
		return nil
	}
	// Supply a background context when settings are loaded outside a live command context.
	if ctx == nil {
		ctx = context.Background()
	}
	upstream := fmt.Sprintf("%s:%d", settings.host, settings.port)
	// Refresh the coexistence include in place when one is already present on disk.
	if settings.proxy == "nginx-existing" {
		o := edge.SharedDefaults(edge.SharedOptions{})
		// Skip startup migration before initial coexistence publication creates the include.
		if _, err := os.Stat(o.Fragment); err == nil {
			return edge.UpgradeSharedController(ctx, o, settings.hostname, upstream)
		}
		return nil
	}
	return nil
}
