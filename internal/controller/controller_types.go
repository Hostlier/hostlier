package controller

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"sync"
	"time"

	"hostlier/internal/appaccess"
	"hostlier/internal/emailauth"
	"hostlier/internal/model"
	"hostlier/internal/recovery"
	"hostlier/internal/store"
	"hostlier/internal/tunnel"
	"hostlier/internal/workflowrun"
	"hostlier/pkg/workflow"

	"golang.org/x/net/http2"
)

// Options configures runtime dependencies, persistence and bounded controller deadlines.
type Options struct {
	// WorkflowConcurrency bounds simultaneous private workflow pods; zero selects four.
	WorkflowConcurrency int
	// WorkflowAPIAddr optionally overrides the loopback listen address for exposed workflow APIs.
	WorkflowAPIAddr string
	// Maintenance is provided only by the installed server executable.
	Maintenance model.ControllerMaintenance
	SSHAccess   model.ControllerSSHAccess
	// TunnelDomain reserves a dedicated wildcard suffix; TunnelURL is the public HTTPS controller origin.
	TunnelDomain, TunnelURL            string
	ManagedCollector                   bool
	CollectorEndpoint, CollectorCAFile string
	CollectorInterval                  time.Duration
	RecoveryDestinations               map[string]*recovery.Destination
	EmailEnrollment                    *emailauth.Service
	// AppAccess carries app-access.yaml; nil falls back to the enrollment sender with a warning.
	AppAccess                          *appaccess.Settings
	StatusInterval, StatusTimeout      time.Duration
	PlanningTimeout                    time.Duration
	Packages                           workflow.Runner
	StateDir                           string
	ConfigPath                         string
	WriteTimeout, LongOperationTimeout time.Duration
	Config                             model.ServerConfig
	Runtime                            model.Runtime
	ResourceManager                    model.ResourceManager
	Hostname, LogPath                  string
	PublicOrigin                       string
	Now                                func() time.Time
	PairingTTL, PlanTTL                time.Duration
	// CronHTTPClient optionally overrides the SSRF-guarded HTTP client for tests.
	CronHTTPClient *http.Client
	// PackageHTTPClient optionally overrides the SSRF-guarded package pull HTTP client for tests.
	PackageHTTPClient *http.Client
	// RelayLoopback overrides the worker's local loopback edge address (defaults to 127.0.0.1:20180).
	RelayLoopback string
	// RelayIngress optionally overrides the edge publisher used to sync master relay routes.
	RelayIngress model.RelayIngressRuntime
}

// ListenOptions selects protected local and TLS remote API listeners.
type ListenOptions struct {
	MasterURL             string
	FleetAddress          string // Dedicated inbound gRPC endpoint; empty disables it.
	MasterFingerprint     string
	ControllerFingerprint string
	SocketPath, Host      string
	Port                  int
	TCP                   bool
	TLSConfig             *tls.Config
}

// Controller owns durable state, listener lifecycle and serialized background execution.
type Controller struct {
	workflowRuns           *workflowrun.Engine
	workflowAPI            *workflowAPIGateway
	workflowCronMu         sync.Mutex
	workflowCronWake       chan struct{}
	fleetAddress           string
	fleetSessions          map[string]*fleetSession
	relayPools             map[string]*ingressPool
	relayTransportOnce     sync.Once
	relayHTTPTransport     *http.Transport
	relayH2CTransport      *http2.Transport
	master                 masterListener
	agentOnly              bool
	tunnelBrokers          map[string]*tunnel.Broker
	access                 accessState
	collectorTransport     collectorTransport
	managed                managedCollectorService
	telemetry              telemetryService
	deviceEpoch            string
	deviceNonces           map[string]int64
	observations           *statusCapture
	human                  humanSecurity
	appAccess              *appaccess.Service
	volumeRestores         map[string]bool
	mu                     sync.Mutex
	opts                   Options
	state                  State
	store                  *store.Store
	servers                []*http.Server
	listeners              []net.Listener
	address                string
	ctx                    context.Context
	cancel                 context.CancelFunc
	wg                     sync.WaitGroup
	execMu                 sync.Mutex
	rates                  map[string]rate
	closed                 bool
	streams                int
	registryPulls          int
	packagePulls           int
	eventPersistedSequence uint64
	privateCleanupNeeded   bool
	operationChange        chan struct{}
	jobChange              chan struct{}
	exportSessions         map[string]exportSession
}
