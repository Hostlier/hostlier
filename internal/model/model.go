// Package model contains the shared CLI/controller/runtime contracts.
package model

import "hostlier/pkg/workflow"

// ServerConfig contains server-wide authorized domains, optional private-network policies and the configuration version.
type ServerConfig struct {
	Version int      `json:"version" yaml:"version"`
	Domains []string `json:"domains" yaml:"domains"`
	// Private marks configured domains as reachable only from operator networks, keyed by domain.
	Private map[string]PrivateDomain `json:"private,omitempty" yaml:"private,omitempty"`
}

// PrivateDomain restricts every route under a configured domain to operator networks with operator-selected certificates.
type PrivateDomain struct {
	// Allow lists the VPN/VPC client CIDRs or addresses that may reach routes under this domain.
	Allow []string  `json:"allow" yaml:"allow"`
	TLS   DomainTLS `json:"tls" yaml:"tls"`
}

// Private-domain certificate sources.
const (
	// TLSFiles serves an operator-supplied certificate chain and key, reloaded when the files change.
	TLSFiles = "files"
	// TLSInternal issues certificates from a Hostlier-owned private CA on this edge.
	TLSInternal = "internal"
	// TLSCA issues certificates from an operator-supplied intermediate CA chained to the operator's root.
	TLSCA = "ca"
	// TLSACME obtains certificates from an operator's private ACME directory such as Vault PKI or step-ca.
	TLSACME = "acme"
)

// DomainTLS selects how a private domain obtains certificates. Paths are absolute files on the edge host.
type DomainTLS struct {
	Mode string `json:"mode" yaml:"mode"`
	// Certificate is the served chain (files) or the intermediate CA chain (ca).
	Certificate string `json:"certificate,omitempty" yaml:"certificate,omitempty"`
	// Key is the served private key (files) or the intermediate CA private key (ca).
	Key string `json:"key,omitempty" yaml:"key,omitempty"`
	// CA is the root certificate that clients trust; required for ca, optional for files and acme.
	CA string `json:"ca,omitempty" yaml:"ca,omitempty"`
	// Directory is the private ACME directory URL (acme only).
	Directory string `json:"directory,omitempty" yaml:"directory,omitempty"`
	// EAB optionally binds ACME registration to an external account (acme only).
	EAB *DomainEAB `json:"eab,omitempty" yaml:"eab,omitempty"`
}

// DomainEAB references ACME external account binding credentials without copying the MAC key into edge configuration.
type DomainEAB struct {
	KeyID      string `json:"keyId" yaml:"keyId"`
	MACKeyFile string `json:"macKeyFile" yaml:"macKeyFile"`
}

// Health defines the HTTP readiness probe used before routing an application.
type Health struct {
	Exec           []string `json:"exec,omitempty" yaml:"exec,omitempty"`
	Path           string   `json:"path" yaml:"path"`
	TimeoutSeconds int      `json:"timeoutSeconds,omitempty" yaml:"timeoutSeconds,omitempty"`
}

// Limits declares the per-container CPU and memory allocation.
type Limits struct {
	CPU    string `json:"cpu,omitempty" yaml:"cpu,omitempty"`
	Memory string `json:"memory,omitempty" yaml:"memory,omitempty"`
}

// Volume declares a persistent mount, requested storage capacity, and optional auto-backup policy.
type Volume struct {
	Mount  string            `json:"mount" yaml:"mount"`
	Size   string            `json:"size" yaml:"size"`
	Backup *DependencyBackup `json:"backup,omitempty" yaml:"backup,omitempty"`
}

// Proxy controls whether the deployment route prefix reaches the application.
type Proxy struct {
	StripPrefix bool `json:"stripPrefix" yaml:"stripPrefix"`
}

// Ingress controls where public TLS and DNS terminate for a deployment.
type Ingress struct {
	// Mode is "" or "direct" (default) or "relay" (master terminates TLS and relays over reverse HTTP/2).
	Mode string `json:"mode,omitempty" yaml:"mode,omitempty"`
}

// IngressModeDirect routes traffic directly to the workload host's own edge.
const IngressModeDirect = "direct"

// IngressModeRelay routes public traffic through the master controller over reverse HTTP/2.
const IngressModeRelay = "relay"

// DefaultRelayLoopback is the worker's internal loopback Caddy listener for relayed apps.
const DefaultRelayLoopback = "127.0.0.1:20180"

// Relayed reports whether this project requests master-relayed public ingress.
func Relayed(p Project) bool {
	return p.Ingress != nil && p.Ingress.Mode == IngressModeRelay
}

// DependencyBackup declares automatic isolated backups for a service-owned database or volume.
type DependencyBackup struct {
	Every       string `json:"every" yaml:"every"`
	Retain      int    `json:"retain" yaml:"retain"`
	Destination string `json:"destination,omitempty" yaml:"destination,omitempty"`
}

// Dependency selects an existing resource or declares an approved provisioned instance.
type Dependency struct {
	Type     string            `json:"type" yaml:"type"`
	Source   string            `json:"source" yaml:"source"`
	Storage  string            `json:"storage,omitempty" yaml:"storage,omitempty"`
	Instance string            `json:"instance,omitempty" yaml:"instance,omitempty"`
	Backup   *DependencyBackup `json:"backup,omitempty" yaml:"backup,omitempty"`
}

// Project is the shared .hostlier deployment contract used by CLI, controller and runtimes.
type Project struct {
	// On pins the default enrolled fleet host (or "local" for the master) when CLI --on is omitted.
	On       string                  `json:"on,omitempty" yaml:"on,omitempty"`
	Swarm    string                  `json:"swarm,omitempty" yaml:"swarm,omitempty"`
	Kind     string                  `json:"kind,omitempty" yaml:"kind,omitempty"`
	Schedule string                  `json:"schedule,omitempty" yaml:"schedule,omitempty"`
	TimeZone string                  `json:"timeZone,omitempty" yaml:"timeZone,omitempty"`
	API      *WorkflowAPI            `json:"api,omitempty" yaml:"api,omitempty"`
	HTTP     *CronHTTP               `json:"http,omitempty" yaml:"http,omitempty"`
	Cron     map[string]CronSchedule `json:"cron,omitempty" yaml:"cron,omitempty"`
	Exports  map[string]MemoryExport `json:"exports,omitempty" yaml:"exports,omitempty"`
	// Packages holds per-package authoring settings; the CLI resolves each section against that package’s contract.
	Packages map[string]map[string]any `yaml:"packages,omitempty" json:"-"`
	// Package selects local CLI hooks and is never sent to the controller.
	Package         string                `yaml:"package,omitempty" json:"-"`
	Fused           *FusedConnection      `json:"fused,omitempty" yaml:"fused,omitempty"`
	Security        *ContainerSecurity    `json:"security,omitempty" yaml:"security,omitempty"`
	Endpoints       map[string]Endpoint   `json:"endpoints,omitempty" yaml:"endpoints,omitempty"`
	PrimaryEndpoint string                `json:"primaryEndpoint,omitempty" yaml:"primaryEndpoint,omitempty"`
	Configs         map[string]ConfigFile `json:"configs,omitempty" yaml:"configs,omitempty"`
	Binds           map[string]BindMount  `json:"binds,omitempty" yaml:"binds,omitempty"`
	Networks        map[string]Network    `json:"networks,omitempty" yaml:"networks,omitempty"`
	Requests        *Limits               `json:"requests,omitempty" yaml:"requests,omitempty"`
	SleepAfter      string                `json:"sleepAfter,omitempty" yaml:"sleepAfter,omitempty"`
	IdleTimeout     string                `json:"idleTimeout,omitempty" yaml:"idleTimeout,omitempty"`
	TimeoutSeconds  int                   `json:"timeoutSeconds,omitempty" yaml:"timeoutSeconds,omitempty"`
	Auth            *FunctionAuth         `json:"auth,omitempty" yaml:"auth,omitempty"`
	Autoscaling     *Autoscaling          `json:"autoscaling,omitempty" yaml:"autoscaling,omitempty"`
	NamespaceImage  string                `json:"namespaceImage,omitempty" yaml:"namespaceImage,omitempty"`
	Source          *Source               `json:"source,omitempty" yaml:"source,omitempty"`
	Workload        string                `json:"workload,omitempty" yaml:"workload,omitempty"`
	Endpoint        *Endpoint             `json:"endpoint,omitempty" yaml:"endpoint,omitempty"`
	Sidecars        map[string]Project    `json:"sidecars,omitempty" yaml:"sidecars,omitempty"`
	Command         []string              `json:"command,omitempty" yaml:"command,omitempty"`
	Args            []string              `json:"args,omitempty" yaml:"args,omitempty"`
	Shutdown        *Shutdown             `json:"shutdown,omitempty" yaml:"shutdown,omitempty"`
	Required        *bool                 `json:"required,omitempty" yaml:"required,omitempty"`

	Replicas     *int                  `json:"replicas,omitempty" yaml:"replicas,omitempty"`
	Workflow     *workflow.Spec        `json:"workflow,omitempty" yaml:"workflow,omitempty"`
	Version      int                   `json:"version" yaml:"version"`
	Name         string                `json:"name" yaml:"name"`
	Image        string                `json:"image" yaml:"image"`
	Port         int                   `json:"port" yaml:"port"`
	Route        string                `json:"route,omitempty" yaml:"route,omitempty"`
	Health       *Health               `json:"health,omitempty" yaml:"health,omitempty"`
	Resources    *Limits               `json:"resources,omitempty" yaml:"resources,omitempty"`
	Env          map[string]string     `json:"env,omitempty" yaml:"env,omitempty"`
	Secrets      map[string]string     `json:"secrets,omitempty" yaml:"secrets,omitempty"`
	Volumes      map[string]Volume     `json:"volumes,omitempty" yaml:"volumes,omitempty"`
	Proxy        *Proxy                `json:"proxy,omitempty" yaml:"proxy,omitempty"`
	Ingress      *Ingress              `json:"ingress,omitempty" yaml:"ingress,omitempty"`
	Dependencies map[string]Dependency `json:"dependencies,omitempty" yaml:"dependencies,omitempty"`
	Bindings     map[string]string     `json:"bindings,omitempty" yaml:"bindings,omitempty"`
	Access       *AccessPolicy         `json:"access,omitempty" yaml:"access,omitempty"`
}

// AccessInvite locks every routed endpoint of an application to invited email addresses.
const AccessInvite = "invite"

// AccessPolicy is an application's visitor access setting; nil means public.
type AccessPolicy struct {
	Mode       string   `json:"mode" yaml:"mode"`
	Invites    []string `json:"invites,omitempty" yaml:"invites,omitempty"`
	SessionTTL string   `json:"sessionTTL,omitempty" yaml:"sessionTTL,omitempty"`
	Clients    []string `json:"clients,omitempty" yaml:"clients,omitempty"`
}

// InviteOnly reports whether the edge must consult the controller before proxying.
func InviteOnly(p Project) bool { return p.Access != nil && p.Access.Mode == AccessInvite }

// Route is a normalized public address and route-conflict identity.
type Route struct {
	Hostname string `json:"hostname"`
	Path     string `json:"path"`
	URL      string `json:"url"`
	Key      string `json:"key"`
}

// DesiredReplicas preserves explicit zero and supplies the omitted default.
func DesiredReplicas(p Project) int {
	// Omitted replica counts retain the single-instance default.
	if p.Replicas == nil {
		return 1
	}
	return *p.Replicas
}
