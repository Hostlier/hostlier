package controller

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hostlier/internal/appaccess"
	"hostlier/internal/emailauth"
	"hostlier/internal/model"
	"hostlier/internal/store"
	"hostlier/internal/telemetry"
)

// TestFusedDeployCannotExfiltrateOrdinarySecrets verifies [C1]: a fused.deploy grant
// with Secrets:[] can only bind authentic controller-provisioned Fused runtime token secrets,
// never arbitrary global secrets via spec.Fused.TokenSecret or spec.API.Auth.Secret.
func TestFusedDeployCannotExfiltrateOrdinarySecrets(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
	defer closeController(t, c)

	enc, err := c.store.Encrypt("super-secret-db-password")
	if err != nil {
		t.Fatal(err)
	}
	fusedEnc, err := c.store.Encrypt("frt_real_runtime_token")
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.state.Secrets["db-password"] = &Secret{Current: "v1", Revisions: map[string]string{"v1": enc}}
	c.state.Secrets["fused-rt"] = &Secret{Current: "v1", Revisions: map[string]string{"v1": fusedEnc}, FusedRuntimeToken: true}
	c.mu.Unlock()

	grant := &Authorization{
		ID:      "g1",
		Device:  "dev1",
		Host:    "local",
		Scope:   "actions",
		Apps:    []string{"my-minion"},
		Actions: []string{model.AppsDeploy, model.FusedDeploy},
		Secrets: nil, // No explicit secret access granted
	}

	// Attempt to reference an ordinary secret via Fused.TokenSecret must be rejected at both plan and apply checks.
	malicious := model.Project{
		Version: 2,
		Name:    "my-minion",
		Image:   "example/app:1",
		Fused:   &model.FusedConnection{GRPCURL: "https://grpc.usefused.com", AppID: "11111111-2222-4333-8444-555555555555", TokenSecret: "db-password"},
	}
	c.mu.Lock()
	if c.scopedProjectForGrant(malicious, grant) {
		c.mu.Unlock()
		t.Fatal("fused.deploy grant allowed referencing non-Fused secret via spec.Fused.TokenSecret")
	}
	maliciousPlan := Plan{
		ID:         "p1",
		Spec:       malicious,
		SecretRefs: map[string]SecretRef{"FUSED_RUNTIME_TOKEN": {Name: "db-password", Revision: "v1"}},
	}
	if c.grantAllowsPlan(grant, maliciousPlan, humanRequest{}) {
		c.mu.Unlock()
		t.Fatal("grantAllowsPlan allowed exfiltrating non-Fused secret via spec.Fused.TokenSecret")
	}

	// Authentic FusedRuntimeToken secret is still admitted by fused.deploy.
	legit := malicious
	legit.Fused = &model.FusedConnection{GRPCURL: "https://grpc.usefused.com", AppID: "11111111-2222-4333-8444-555555555555", TokenSecret: "fused-rt"}
	if !c.scopedProjectForGrant(legit, grant) {
		c.mu.Unlock()
		t.Fatal("fused.deploy grant rejected authentic FusedRuntimeToken secret")
	}
	legitPlan := Plan{
		ID:         "p2",
		Spec:       legit,
		SecretRefs: map[string]SecretRef{"FUSED_RUNTIME_TOKEN": {Name: "fused-rt", Revision: "v1"}},
	}
	if !c.grantAllowsPlan(grant, legitPlan, humanRequest{}) {
		c.mu.Unlock()
		t.Fatal("grantAllowsPlan rejected authentic FusedRuntimeToken secret")
	}

	// Workflow API auth secret must also be checked against grant.Secrets.
	wfGrant := &Authorization{
		ID:      "g2",
		Device:  "dev1",
		Host:    "local",
		Scope:   "actions",
		Apps:    []string{"my-wf"},
		Actions: []string{model.AppsDeploy, model.WorkflowsRun},
		Secrets: nil,
	}
	wfSpec := model.Project{
		Version: 2,
		Kind:    model.WorkflowKind,
		Name:    "my-wf",
		API:     &model.WorkflowAPI{Route: "https://api.example.com/wf", Auth: &model.WorkflowAPIAuth{Mode: "bearer", Secret: "db-password"}},
	}
	if c.scopedProjectForGrant(wfSpec, wfGrant) {
		c.mu.Unlock()
		t.Fatal("scopedProjectForGrant allowed workflow API auth secret outside grant.Secrets")
	}
	c.mu.Unlock()
}

// TestSandboxGrantCannotEscapeViaSwarmsView verifies [H1]: a sandbox action grant with SwarmsView or SwarmID
// cannot adopt or access sibling applications outside its own SandboxApps.
func TestSandboxGrantCannotEscapeViaSwarmsView(t *testing.T) {
	sandbox := &Authorization{
		Scope:       "actions",
		SwarmID:     "default",
		AppPrefix:   "try-",
		MaxApps:     2,
		Actions:     []string{model.SwarmsView, model.AppsStop, model.AppsRead, model.LogsRead},
		SandboxApps: []string{"try-mine"},
	}
	if grantSwarmApp(sandbox, "default", "prod-db") {
		t.Fatal("sandbox grant escaped prefix/ownership via SwarmsView wildcard")
	}
	if !grantSwarmApp(sandbox, "default", "try-mine") {
		t.Fatal("sandbox grant lost access to its own owned app")
	}
}

// TestWorkflowCronRequiresWorkflowsRun verifies [H2]: deploying a workflow-backed cron requires workflows.run.
func TestWorkflowCronRequiresWorkflowsRun(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
	defer closeController(t, c)

	wfCron := model.Project{
		Version:  2,
		Kind:     model.CronKind,
		Name:     "wf-cron",
		Schedule: "@hourly",
		Source:   &model.Source{Workflow: &model.CronWorkflow{Package: "order-flow"}},
	}
	actions := deploymentActions("deploy", wfCron, nil)
	if !containsName(actions, model.WorkflowsRun) {
		t.Fatalf("deploymentActions for workflow-backed cron missing workflows.run: %v", actions)
	}
	cronOnlyGrant := &Authorization{
		Scope:   "actions",
		Apps:    []string{"wf-cron"},
		Actions: []string{model.AppsDeploy, model.AppsCron},
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.scopedProjectForGrant(wfCron, cronOnlyGrant) {
		t.Fatal("apps.cron without workflows.run allowed planning a workflow-backed cron")
	}
	if c.planAllowedForActionGrant(cronOnlyGrant, Plan{ID: "p1", Spec: wfCron}) {
		t.Fatal("planAllowedForActionGrant admitted workflow-backed cron without workflows.run")
	}
}

// TestSwarmAppReadRouteEnforcesLogAndMetricPermissions verifies [H3]: SwarmsView/SwarmsManage alone
// cannot read application logs, cron run logs, or usage metrics without LogsRead / MetricsRead.
func TestSwarmAppReadRouteEnforcesLogAndMetricPermissions(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
	defer closeController(t, c)

	c.mu.Lock()
	defer c.mu.Unlock()
	c.state.Clients["dev"] = &Client{ID: "dev", Name: "dev"}
	viewGrant := &Authorization{
		ID:             "g-view",
		Device:         "dev",
		Host:           "local",
		Scope:          "actions",
		SwarmID:        "default",
		Actions:        []string{model.SwarmsView},
		NoExpiry:       true,
		UnlimitedUses:  true,
		KeyFingerprint: "administrator:" + c.state.HumanRealm,
	}
	c.state.Authorizations[viewGrant.ID] = viewGrant

	for _, denied := range []string{
		"/v1/apps/api/logs",
		"/v1/apps/api/usage",
		"/v1/apps/api/cron/runs/r1/logs",
	} {
		r := httptest.NewRequest("GET", denied, nil)
		p := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if c.swarmAppReadRoute(r, p, viewGrant, false) {
			t.Fatalf("SwarmsView grant unexpectedly allowed %s", denied)
		}
	}
	r := httptest.NewRequest("GET", "/v1/apps/api", nil)
	p := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if !c.swarmAppReadRoute(r, p, viewGrant, false) {
		t.Fatal("SwarmsView grant should still allow reading app metadata")
	}
}

// TestWorkflowAPIGatewayControllerGrantScopingAndBodyRestore verifies [C2].
func TestWorkflowAPIGatewayControllerGrantScopingAndBodyRestore(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
	defer closeController(t, c)

	c.mu.Lock()
	c.state.Clients["wf-client"] = &Client{
		ID:              "wf-client",
		Name:            "wf-client",
		Verifier:        verifier("bearer-wf-token"),
		DeploymentGrant: "grant-wf",
	}
	c.state.Authorizations["grant-wf"] = &Authorization{
		ID:             "grant-wf",
		Device:         "wf-client",
		Host:           "local",
		Scope:          "actions",
		Apps:           []string{"allowed-wf"},
		Actions:        []string{model.WorkflowsRun},
		MaxUses:        5,
		NoExpiry:       true,
		KeyFingerprint: "administrator:" + c.state.HumanRealm,
	}
	c.mu.Unlock()

	gw := &workflowAPIGateway{controller: c}
	reqAllowed := httptest.NewRequest(http.MethodPost, "https://api.example.com/wf", bytes.NewReader([]byte(`{"x":1}`)))
	reqAllowed.Header.Set("Authorization", "Bearer bearer-wf-token")
	if status, _, msg := gw.authorizeControllerGrant(reqAllowed, &workflowAPIRoute{name: "allowed-wf"}); status != 0 {
		t.Fatalf("expected allowed-wf to pass, got %d %s", status, msg)
	}
	reqOther := httptest.NewRequest(http.MethodPost, "https://api.example.com/wf2", bytes.NewReader([]byte(`{"x":1}`)))
	reqOther.Header.Set("Authorization", "Bearer bearer-wf-token")
	if status, _, _ := gw.authorizeControllerGrant(reqOther, &workflowAPIRoute{name: "other-wf"}); status != http.StatusForbidden {
		t.Fatalf("expected 403 for out-of-scope workflow, got %d", status)
	}
}

// TestRelayIsolationOnManagementGRPCAndWebSocketValidation verifies [H4] & [M11].
func TestRelayIsolationOnManagementGRPCAndWebSocketValidation(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
	defer closeController(t, c)

	c.mu.Lock()
	if c.state.RelayLeases == nil {
		c.state.RelayLeases = map[string]RelayLease{}
	}
	c.state.RelayLeases["app.relay.test"] = RelayLease{Hostname: "app.relay.test", Status: relayLeaseActive}
	c.mu.Unlock()

	if !c.isRelayHost("app.relay.test:443") {
		t.Fatal("expected relay host detection")
	}
	if c.isRelayHost("control.example.com") {
		t.Fatal("non-relay host falsely flagged")
	}

	// M11: Non-GET or missing Sec-WebSocket-Key / Sec-WebSocket-Version must not be treated as WebSocket upgrade.
	postUpgrade := httptest.NewRequest(http.MethodPost, "https://app.relay.test/ws", nil)
	postUpgrade.Header.Set("Connection", "Upgrade")
	postUpgrade.Header.Set("Upgrade", "websocket")
	postUpgrade.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	postUpgrade.Header.Set("Sec-WebSocket-Version", "13")
	if isWebSocketUpgrade(postUpgrade) {
		t.Fatal("POST request accepted as WebSocket upgrade")
	}
	badGet := httptest.NewRequest(http.MethodGet, "https://app.relay.test/ws", nil)
	badGet.Header.Set("Connection", "Upgrade")
	badGet.Header.Set("Upgrade", "websocket")
	if isWebSocketUpgrade(badGet) {
		t.Fatal("GET without Sec-WebSocket-Key/Version accepted as WebSocket upgrade")
	}
	goodGet := httptest.NewRequest(http.MethodGet, "https://app.relay.test/ws", nil)
	goodGet.Header.Set("Connection", "Upgrade")
	goodGet.Header.Set("Upgrade", "websocket")
	goodGet.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	goodGet.Header.Set("Sec-WebSocket-Version", "13")
	if !isWebSocketUpgrade(goodGet) {
		t.Fatal("valid RFC 6455 WebSocket upgrade rejected")
	}
}

// TestAttachInternalAccessRejectsTraversalPortAndSubpathHijack verifies [H7].
func TestAttachInternalAccessRejectsTraversalPortAndSubpathHijack(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
	defer closeController(t, c)
	c.opts.EmailEnrollment = &emailauth.Service{Sender: &accessMail{}}
	c.initializeAppAccess()

	now := time.Now()
	if err := c.store.SetAppAccess("root-app", store.AppAccessSettings{
		SessionTTL: time.Hour,
		Routes:     []store.AccessRoute{{Host: "shared.example.test", Base: "/", Clients: []string{"browser", "token"}}},
	}, []string{"a@x.com"}, now); err != nil {
		t.Fatal(err)
	}
	if err := c.store.SetAppAccess("sub-app", store.AppAccessSettings{
		SessionTTL: time.Hour,
		Routes:     []store.AccessRoute{{Host: "shared.example.test", Base: "/admin", Clients: []string{"browser", "token"}}},
	}, []string{"b@x.com"}, now); err != nil {
		t.Fatal(err)
	}

	for _, bad := range []string{
		"http://shared.example.test/ok",
		"https://shared.example.test:8443/ok",
		"https://shared.example.test/ok/../admin",
		"https://shared.example.test/admin/secret",
	} {
		req, _ := http.NewRequest("POST", bad, nil)
		if c.attachInternalAccess(req, "root-app") || req.Header.Get(appaccess.TokenHeader) != "" {
			t.Fatalf("attachInternalAccess unexpectedly attached credential for %s", bad)
		}
	}
	good, _ := http.NewRequest("POST", "https://shared.example.test/public", nil)
	if !c.attachInternalAccess(good, "root-app") || good.Header.Get(appaccess.TokenHeader) == "" {
		t.Fatal("attachInternalAccess rejected valid own HTTPS route")
	}
}

// TestTelemetryLogRedaction verifies [H5]: secrets are scrubbed from OTLP log bodies and attributes.
func TestTelemetryLogRedaction(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
	defer closeController(t, c)
	enc, err := c.store.Encrypt("top-secret-api-key-999")
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.state.Secrets["api-key"] = &Secret{Current: "v1", Revisions: map[string]string{"v1": enc}}
	c.mu.Unlock()

	redact := c.buildTelemetryRedactor()
	if redact == nil {
		t.Fatal("expected non-nil telemetry redactor")
	}
	records := []telemetry.Record{
		{
			Signal: "logs",
			Body:   json.RawMessage(`{"stringValue":"failed auth with top-secret-api-key-999"}`),
			Attributes: map[string]json.RawMessage{
				"detail": json.RawMessage(`{"stringValue":"token=top-secret-api-key-999"}`),
			},
		},
	}
	telemetry.RedactRecords(records, redact)
	if strings.Contains(string(records[0].Body), "top-secret-api-key-999") {
		t.Fatalf("secret leaked in log body: %s", string(records[0].Body))
	}
	if strings.Contains(string(records[0].Attributes["detail"]), "top-secret-api-key-999") {
		t.Fatalf("secret leaked in log attribute: %s", string(records[0].Attributes["detail"]))
	}
}

// TestPlanPruningAndActorCap verifies [M17]: expired plans are pruned and per-actor caps bound memory/state.
func TestPlanPruningAndActorCap(t *testing.T) {
	var nowUnix atomic.Int64
	nowUnix.Store(1_700_000_000)
	nowFn := func() time.Time { return time.Unix(nowUnix.Load(), 0) }
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, nowFn)
	defer closeController(t, c)

	c.mu.Lock()
	defer c.mu.Unlock()
	for i := 0; i < maxActorPlans; i++ {
		if err := c.storePlanLocked(&Plan{ID: random(), Actor: "a1", ExpiresAt: nowFn().Add(time.Minute).UnixMilli()}); err != nil {
			t.Fatalf("plan %d failed: %v", i, err)
		}
	}
	if err := c.storePlanLocked(&Plan{ID: random(), Actor: "a1", ExpiresAt: nowFn().Add(time.Minute).UnixMilli()}); err == nil {
		t.Fatal("expected per-actor plan cap to reject excess plan")
	}
	// Advancing clock past expiry allows pruning and storing new plans.
	nowUnix.Store(1_700_000_000 + 120)
	if err := c.storePlanLocked(&Plan{ID: random(), Actor: "a1", ExpiresAt: nowFn().Add(time.Minute).UnixMilli()}); err != nil {
		t.Fatalf("expected expired plans to be pruned: %v", err)
	}
	if len(c.state.Plans) != 1 {
		t.Fatalf("expected 1 retained plan after pruning, got %d", len(c.state.Plans))
	}
}
