// Package runtime implements the owned Kubernetes workloads and private edge.
package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"hostlier/internal/config"
	"hostlier/internal/dockerlogin"
	"hostlier/internal/model"
)

// Options configures private runtime transport, ownership paths and readiness limits.
type Options struct {
	// K3sSecurity is loaded from the protected node policy on managed installations.
	K3sSecurity *K3sSecurityPolicy
	// DockerLogin is the read-only server-account login source selected during installation.
	DockerLogin            *dockerlogin.Source
	KubeBinary, Kubeconfig string
	KubeRun                func(context.Context, []string, []byte) ([]byte, error)
	// WorkflowCommand injects private pod streaming and containerd commands for execution tests.
	WorkflowCommand                                                                   func(context.Context, []string, io.Reader, io.Writer) error
	Type, StateDir, CaddyAdmin, ControllerUpstream, Hostname, ProbeHost, UpstreamHost string
	Proxy, NginxDirectory, RelayLoopback                                              string
	SkipPublicHTTPSProbe                                                              bool
	HealthTimeout                                                                     time.Duration
	RegistryCredentials                                                               map[string]RegistryCredential
	// PrivateDomains restricts routes under these domains to operator networks with operator-selected certificates.
	PrivateDomains map[string]model.PrivateDomain
}

// Runtime owns private edge access, durable runtime metadata and shared state for K3s.
type Runtime struct {
	idle             *idleGateway
	idleAuthMu       sync.Mutex
	idleAuth         map[string]string
	idleAuthResolver func(string) (string, error)
	edgeMu           sync.Mutex
	// privateApplied is the private-certificate fingerprint last loaded into Caddy, guarded by edgeMu.
	privateApplied string
	// relayRoutes holds master-leased hostnames reconciled alongside local apps, guarded by edgeMu.
	relayRoutes []model.RelayEdgeRoute
	// testEdgePort overrides the local HTTPS edge port in tests only.
	testEdgePort  string
	stateFilename string
	options       Options
	web           *http.Client
	mu            sync.Mutex
	collectorMu   sync.Mutex
	owner         string
}

// appRecord persists the active workload specification and the metadata needed for rollback.
type appRecord struct {
	IdleSleeping      bool               `json:"idleSleeping,omitempty"`
	EndpointUpstreams map[string]string  `json:"endpointUpstreams,omitempty"`
	Autoscaling       *autoscalingRecord `json:"autoscaling,omitempty"`
	// PreviousRuntimeID durably identifies source capacity awaiting graceful drain after cutover.
	PreviousRuntimeID  string   `json:"previousRuntimeId,omitempty"`
	DependencyNetworks []string `json:"dependencyNetworks,omitempty"`
	model.Deployment
	Spec                 model.Project `json:"spec"`
	Upstream             string        `json:"upstream"`
	Volumes              []string      `json:"volumes"`
	OperationID          string        `json:"operationId"`
	StorageQuotaEnforced bool          `json:"storageQuotaEnforced"`
	// PullSecret records that the k3s namespace holds this app's registry pull secret.
	PullSecret bool `json:"pullSecret,omitempty"`
}

// state separates live application records from data retained after deletion.
type state struct {
	Apps     map[string]appRecord `json:"apps"`
	Retained map[string]appRecord `json:"retained"`
}

var digestPattern = regexp.MustCompile(`@sha256:[a-f0-9]{64}$`)

// shortHash derives stable bounded names without exposing full server paths or operation IDs.
func shortHash(v string) string { h := sha256.Sum256([]byte(v)); return hex.EncodeToString(h[:])[:16] }

// New constructs the Kubernetes runtime and validates private administration settings.
func New(o Options) (model.Runtime, error) {
	// Validate all constructor ownership and edge preconditions together.
	if err := validateRuntimeOptions(o); err != nil {
		return nil, err
	}
	if o.Type == "" {
		o.Type = "k3s"
	}
	if o.Type == "docker" {
		return nil, model.Err("UNSUPPORTED_RUNTIME", "Docker runtime was removed; use k3s (migrate existing Docker servers on v0.1.17 before upgrading)")
	}
	if o.Type != "k3s" {
		return nil, model.Err("UNSUPPORTED_RUNTIME", "Supported runtime is k3s")
	}
	return newK3s(o)
}

// newRuntimeBase initializes edge access and state ownership for K3s.
func newRuntimeBase(o Options) (*Runtime, error) {
	o = runtimeDefaults(o)
	o.CaddyAdmin = strings.TrimRight(o.CaddyAdmin, "/")
	admin, e := url.Parse(o.CaddyAdmin)
	// Require Caddy administration to stay on unencrypted local loopback HTTP.
	if e != nil || admin.Scheme != "http" || !(admin.Hostname() == "localhost" || net.ParseIP(admin.Hostname()) != nil && net.ParseIP(admin.Hostname()).IsLoopback()) {
		return nil, model.Err("CADDY_PRIVATE", "Caddy administration must use private loopback HTTP")
	}
	return &Runtime{options: o, owner: shortHash(o.StateDir), web: &http.Client{Timeout: 15 * time.Second}}, nil
}

// labels binds created objects to this server and application ownership scope.
func (r *Runtime) labels(app string) map[string]string {
	return map[string]string{"io.hostlier.managed": "true", "io.hostlier.owner": r.owner, "io.hostlier.app": app}
}

// owned verifies managed status, server identity and optional application ownership.
func (r *Runtime) owned(labels map[string]string, app string) bool {
	return labels["io.hostlier.managed"] == "true" && labels["io.hostlier.owner"] == r.owner && (app == "" || labels["io.hostlier.app"] == app)
}

// request sends bounded JSON HTTP requests while preserving structured runtime status codes.
func request(ctx context.Context, client *http.Client, method, target string, body any, headers map[string]string) ([]byte, error) {
	var reader io.Reader
	// Marshal only requests that carry a JSON body.
	if body != nil {
		data, e := json.Marshal(body)
		// Do not send a partially encoded request body.
		if e != nil {
			return nil, e
		}
		reader = bytes.NewReader(data)
	}
	req, e := http.NewRequestWithContext(ctx, method, target, reader)
	// Preserve invalid-request errors before transport execution.
	if e != nil {
		return nil, model.Err("RUNTIME_REQUEST", "Invalid runtime request")
	}
	// Advertise JSON only when a request body was supplied.
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// Attach only the explicitly supplied per-request headers.
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, e := client.Do(req)
	// Normalize transport failures without exposing daemon or registry details.
	if e != nil {
		return nil, model.Err("RUNTIME_CONNECTION", "Cannot connect to runtime endpoint")
	}
	defer res.Body.Close()
	data, e := io.ReadAll(io.LimitReader(res.Body, 32*1024*1024+1))
	// Reject interrupted or oversized responses before decoding them.
	if e != nil || len(data) > 32*1024*1024 {
		return nil, model.Err("RUNTIME_RESPONSE", "Runtime response exceeded its limit")
	}
	// Preserve HTTP failure status without returning raw provider response bodies.
	if res.StatusCode >= 400 {
		return nil, model.Err(fmt.Sprintf("HTTP_%d", res.StatusCode), fmt.Sprintf("Runtime request failed (%d)", res.StatusCode))
	}
	return data, nil
}

// hasCode matches stable runtime error codes without string inspection.
func hasCode(e error, code string) bool { v, ok := e.(*model.Error); return ok && v.Code == code }

// read loads durable runtime metadata and initializes missing collections.
func (r *Runtime) read() (state, error) {
	s := state{Apps: map[string]appRecord{}, Retained: map[string]appRecord{}}
	data, e := os.ReadFile(filepath.Join(r.options.StateDir, r.stateFile()))
	// A fresh installation starts with empty live and retained application maps.
	if os.IsNotExist(e) {
		return s, nil
	}
	// Preserve unexpected read failures instead of silently losing ownership metadata.
	if e != nil {
		return s, e
	}
	e = json.Unmarshal(data, &s)
	// Initialize legacy or empty live application collections.
	if s.Apps == nil {
		s.Apps = map[string]appRecord{}
	}
	// Initialize retained-data tracking when absent from older state.
	if s.Retained == nil {
		s.Retained = map[string]appRecord{}
	}
	return s, e
}

// atomicWrite durably replaces protected runtime metadata through a staging file.
func atomicWrite(path string, data []byte) error {
	// Create the protected parent before opening the staging record.
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	f, e := os.OpenFile(path+".tmp", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	// Do not write metadata when its staging file cannot be opened.
	if e != nil {
		return e
	}
	// Sync only a completely written record.
	if _, e = f.Write(data); e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	// A failed write or sync must leave the previous metadata intact.
	if e != nil {
		return e
	}
	// Do not activate a record whose file close failed.
	if ce != nil {
		return ce
	}
	// Atomically publish the completed runtime record.
	if e = os.Rename(path+".tmp", path); e != nil {
		return e
	}
	d, e := os.Open(filepath.Dir(path))
	// Require parent-directory access before confirming rename durability.
	if e != nil {
		return e
	}
	defer d.Close()
	return d.Sync()
}

// save serializes current runtime metadata and commits it atomically.
func (r *Runtime) save(s state) error {
	data, e := json.Marshal(s)
	// Do not replace durable state with unencodable metadata.
	if e != nil {
		return e
	}
	return atomicWrite(filepath.Join(r.options.StateDir, r.stateFile()), data)
}

// ParseMemory retains the runtime API while sharing checked byte conversion with planning.
func ParseMemory(v string) (int64, error) { return config.ParseMemory(v) }

// pause waits without losing context cancellation.
func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// stateFile selects the durable Kubernetes runtime metadata file.
func (r *Runtime) stateFile() string {
	if r.stateFilename != "" {
		return r.stateFilename
	}
	return "runtime-k3s.json"
}

// runtimeDefaults supplies shared state, private endpoints and readiness bounds.
func runtimeDefaults(o Options) Options {
	if o.StateDir == "" {
		o.StateDir = "/var/lib/hostlier"
	}
	if o.CaddyAdmin == "" {
		o.CaddyAdmin = "http://127.0.0.1:2019"
	}
	if o.ControllerUpstream == "" {
		o.ControllerUpstream = "127.0.0.1:7463"
	}
	if o.ProbeHost == "" {
		o.ProbeHost = "127.0.0.1"
	}
	if o.UpstreamHost == "" {
		o.UpstreamHost = "127.0.0.1"
	}
	if o.HealthTimeout == 0 {
		o.HealthTimeout = 60 * time.Second
	}
	if o.RelayLoopback == "" {
		o.RelayLoopback = model.DefaultRelayLoopback
	}
	return o
}
