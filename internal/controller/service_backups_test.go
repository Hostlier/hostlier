package controller

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hostlier/internal/model"
)

type swarmK3sRuntime struct {
	recordingRuntime
}

func (r *swarmK3sRuntime) Name() string { return "k3s" }

type swarmStreamingResources struct {
	recordingResources
	name     string
	payload  map[string][]byte
	restored map[string][]byte
}

func (r *swarmStreamingResources) Name() string { return r.name }

func (r *swarmStreamingResources) BackupTo(_ context.Context, name string, _ model.ResourceContext, dst io.Writer) (int64, error) {
	data := r.payload[name]
	if len(data) == 0 {
		data = []byte("dump-" + name)
	}
	n, err := dst.Write(data)
	return int64(n), err
}

func (r *swarmStreamingResources) RestoreFrom(_ context.Context, name string, src io.Reader, _ int64, _ model.ResourceContext) error {
	data, err := io.ReadAll(src)
	if err != nil {
		return err
	}
	if r.restored == nil {
		r.restored = map[string][]byte{}
	}
	r.restored[name] = data
	return nil
}

func waitRecoveryJobSucceeded(t *testing.T, c *Controller, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		job := c.state.RecoveryJobs[id]
		status := ""
		errMsg := ""
		if job != nil {
			status = job.Status
			errMsg = job.Error
		}
		c.mu.Unlock()
		if status == "succeeded" {
			return
		}
		if status == "failed" || status == "uncertain" {
			t.Fatalf("recovery job %s ended in %s: %s", id, status, errMsg)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("recovery job %s timed out", id)
}

func TestSwarmServiceAutoBackupAndStrictIsolation(t *testing.T) {
	now := time.Now().Add(-8 * time.Hour)
	dir := t.TempDir()
	resMgr := &swarmStreamingResources{
		name: "k3s",
		payload: map[string][]byte{
			"invoicer-db": []byte("secret-invoicer-pg-dump"),
			"reporter-db": []byte("secret-reporter-pg-dump"),
		},
	}
	c, err := New(Options{
		StateDir:             dir,
		Config:               model.ServerConfig{Version: 1, Domains: []string{"example.com"}},
		Runtime:              &swarmK3sRuntime{},
		ResourceManager:      resMgr,
		Hostname:             "hostlier.example.com",
		Now:                  func() time.Time { return now },
		LongOperationTimeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer closeController(t, c)

	req := func(method, path string, body any, want int) map[string]any {
		t.Helper()
		status, out := call(t, c, true, method, path, body, "")
		if status != want {
			t.Fatalf("%s %s returned %d, want %d: %+v", method, path, status, want, out)
		}
		return out
	}

	// Create two named swarms on K3s.
	req("POST", "/v1/swarms", map[string]any{"name": "billing"}, 200)
	req("POST", "/v1/swarms", map[string]any{"name": "analytics"}, 200)

	// Deploy two services in the SAME swarm (billing), each with its own auto-backed-up DB.
	deployService := func(name, route string) {
		t.Helper()
		spec := project()
		spec.Name = name
		spec.Swarm = "billing"
		spec.Route = route
		spec.Dependencies = map[string]model.Dependency{
			"db": {
				Type:    "postgres",
				Source:  "provision",
				Storage: "5Gi",
				Backup: &model.DependencyBackup{
					Every:  "1h",
					Retain: 2,
				},
			},
		}
		spec.Bindings = map[string]string{"DATABASE_URL": "db.url"}
		plan := req("POST", "/v1/plans", map[string]any{"spec": spec}, 200)
		op := resourceApply(t, c, plan, "deploy-"+name)
		if op["status"] != "succeeded" {
			t.Fatalf("deploy %s failed: %+v", name, op)
		}
	}

	deployService("invoicer", "invoicer.example.com")
	deployService("reporter", "reporter.example.com")

	// Verify auto-backup policies were created automatically and strictly bound to each service.
	invList := req("GET", "/v1/apps/invoicer/backups", nil, 200)
	invPolicies := invList["policies"].(map[string]any)
	if len(invPolicies) != 1 || invPolicies["svc-invoicer-db"] == nil {
		t.Fatalf("expected svc-invoicer-db policy, got %+v", invPolicies)
	}
	if invPolicies["svc-reporter-db"] != nil {
		t.Fatalf("invoicer policy list leaked reporter policy: %+v", invPolicies)
	}

	// Advance clock 3 times to run 3 scheduled auto-backups for each service and verify retain=2 pruning.
	var lastInvBackupID string
	for i := 0; i < 3; i++ {
		now = now.Add(2 * time.Hour)
		c.scheduleBackups()
		// Wait for all queued jobs from this tick to finish.
		c.mu.Lock()
		ids := make([]string, 0, len(c.state.RecoveryJobs))
		for id, job := range c.state.RecoveryJobs {
			if job.Status == "queued" || job.Status == "running" {
				ids = append(ids, id)
			}
		}
		c.mu.Unlock()
		if len(ids) < 2 {
			t.Fatalf("tick %d expected at least 2 scheduled service backup jobs, got %d", i, len(ids))
		}
		for _, id := range ids {
			waitRecoveryJobSucceeded(t, c, id)
		}
	}

	// Each service must see ONLY its own 2 retained backups (oldest pruned along with its .backup file).
	invList = req("GET", "/v1/apps/invoicer/backups", nil, 200)
	invBackups := invList["backups"].(map[string]any)
	if len(invBackups) != 2 {
		t.Fatalf("expected 2 retained backups for invoicer, got %d: %+v", len(invBackups), invBackups)
	}
	for id, raw := range invBackups {
		b := raw.(map[string]any)
		if b["ownerApplication"] != "invoicer" {
			t.Fatalf("unexpected backup owner in invoicer list: %+v", b)
		}
		lastInvBackupID = id
	}

	repList := req("GET", "/v1/apps/reporter/backups", nil, 200)
	repBackups := repList["backups"].(map[string]any)
	if len(repBackups) != 2 {
		t.Fatalf("expected 2 retained backups for reporter, got %d: %+v", len(repBackups), repBackups)
	}
	var lastRepBackupID string
	for id := range repBackups {
		lastRepBackupID = id
	}

	// Verify pruned backup blob was actually removed from disk (only 4 total .backup blobs remain).
	entries, _ := os.ReadDir(dir)
	blobCount := 0
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".backup" {
			blobCount++
		}
	}
	if blobCount != 4 {
		t.Fatalf("expected 4 retained encrypted backup blobs on disk (2 per service), got %d", blobCount)
	}

	// Cross-service isolation via app-scoped routes: reporter CANNOT export or restore invoicer's backup!
	req("POST", "/v1/apps/reporter/backups/"+lastInvBackupID+"/export-sessions", map[string]any{}, 404)
	req("POST", "/v1/apps/reporter/backups/"+lastInvBackupID+"/restore", map[string]any{"target": "stolen-db"}, 404)
	// The single-shot app export route no longer exists: data release always needs an approved session.
	req("GET", "/v1/apps/invoicer/backups/"+lastInvBackupID+"/export", nil, 404)
	req("GET", "/v1/apps/invoicer/backups/"+lastInvBackupID+"/chunks?offset=0", nil, 403)

	// Invoicer CAN open a session for its own backup and download its exact decrypted payload.
	sess := req("POST", "/v1/apps/invoicer/backups/"+lastInvBackupID+"/export-sessions", map[string]any{}, 200)
	page := req("GET", "/v1/apps/invoicer/backups/"+lastInvBackupID+"/chunks?session="+sess["sessionId"].(string)+"&offset=0", nil, 200)
	if raw, _ := base64.StdEncoding.DecodeString(page["data"].(string)); string(raw) != "secret-invoicer-pg-dump" || page["ownerApplication"] != "invoicer" {
		t.Fatalf("unexpected export chunk: %+v", page)
	}

	// Scoped token isolation: grant a device apps.backups ONLY for invoicer in billing swarm.
	now = time.Now()
	invoicerAPI, _, _ := pairedScopeFixture(t, c, deploymentScope{Swarm: "billing", Apps: []string{"invoicer"}, Actions: []string{model.AppsBackups}, DurationSeconds: 3600, MaxUses: 20})
	swarmReaderAPI, _, _ := pairedScopeFixture(t, c, deploymentScope{Swarm: "billing", Actions: []string{model.SwarmsView, model.AppsRead}, DurationSeconds: 3600, MaxUses: 20})

	// dev-invoicer can list its backups.
	var invOut map[string]any
	if err := invoicerAPI.Request(context.Background(), "GET", "/v1/apps/invoicer/backups", nil, &invOut); err != nil || len(invOut["backups"].(map[string]any)) != 2 {
		t.Fatalf("invoicer scoped client failed to list own backups: err=%v out=%+v", err, invOut)
	}
	sessionPath := "/v1/apps/invoicer/backups/" + lastInvBackupID + "/export-sessions"
	// A direct export-session request is refused: data release must go through retained approval.
	var direct map[string]any
	if err := invoicerAPI.Request(context.Background(), "POST", sessionPath, map[string]any{}, &direct); err == nil {
		t.Fatalf("export session opened without approval: %+v", direct)
	}
	// The exact-app apps.backups grant authorizes the retained approval, which then opens the session.
	approval, err := actionProposal(invoicerAPI, sessionPath, map[string]any{})
	if err != nil {
		t.Fatalf("invoicer scoped export approval failed: %v", err)
	}
	var scopedSess map[string]any
	if err := invoicerAPI.Request(context.Background(), "POST", "/v1/approvals/"+approval["id"].(string)+"/execute", map[string]any{}, &scopedSess); err != nil || scopedSess["sessionId"] == nil {
		t.Fatalf("approved export session not opened: %v %+v", err, scopedSess)
	}
	var chunkOut map[string]any
	if err := invoicerAPI.Request(context.Background(), "GET", "/v1/apps/invoicer/backups/"+lastInvBackupID+"/chunks?session="+scopedSess["sessionId"].(string)+"&offset=0", nil, &chunkOut); err != nil {
		t.Fatalf("invoicer scoped client failed to download own backup: %v", err)
	}
	// Another caller cannot reuse the owner's session.
	if err := swarmReaderAPI.Request(context.Background(), "GET", "/v1/apps/invoicer/backups/"+lastInvBackupID+"/chunks?session="+scopedSess["sessionId"].(string)+"&offset=0", nil, &chunkOut); err == nil {
		t.Fatal("export session was usable by another device")
	}
	// dev-invoicer is DENIED access to reporter's backups (even in the same billing swarm!).
	var deniedOut map[string]any
	if err := invoicerAPI.Request(context.Background(), "GET", "/v1/apps/reporter/backups", nil, &deniedOut); err == nil {
		t.Fatalf("expected error for invoicer client accessing reporter backups, got %+v", deniedOut)
	}
	if _, err := actionProposal(invoicerAPI, "/v1/backups/"+lastRepBackupID+"/export-sessions", map[string]any{}); err == nil {
		t.Fatal("invoicer client was able to request reporter's backup through the global route")
	}
	// A swarm-wide viewer without exact-app apps.backups is also DENIED access to invoicer's DB backups.
	if err := swarmReaderAPI.Request(context.Background(), "GET", "/v1/apps/invoicer/backups", nil, &deniedOut); err == nil {
		t.Fatalf("expected error for swarm-wide viewer accessing invoicer DB backups, got %+v", deniedOut)
	}

	// Restoring invoicer's backup inherits exclusive ownership & BackupIsolated=true.
	restorePlan := req("POST", "/v1/apps/invoicer/backups/"+lastInvBackupID+"/restore", map[string]any{"target": "invoicer-db-restored"}, 200)
	restoreOp := resourceApply(t, c, restorePlan, "restore-invoicer")
	if restoreOp["status"] != "succeeded" {
		t.Fatalf("restore failed: %+v", restoreOp)
	}
	if !bytes.Equal(resMgr.restored["invoicer-db-restored"], []byte("secret-invoicer-pg-dump")) {
		t.Fatalf("unexpected restored payload: %q", string(resMgr.restored["invoicer-db-restored"]))
	}

	// Reporter MUST NOT be able to attach to invoicer's DB OR invoicer's restored DB via source: existing.
	for _, targetDB := range []string{"invoicer-db", "invoicer-db-restored"} {
		badSpec := project()
		badSpec.Name = "reporter"
		badSpec.Swarm = "billing"
		badSpec.Route = "reporter.example.com"
		badSpec.Dependencies = map[string]model.Dependency{
			"stolen": {Type: "postgres", Source: "existing", Instance: targetDB},
		}
		badSpec.Bindings = map[string]string{"DATABASE_URL": "stolen.url"}
		denied := req("POST", "/v1/plans", map[string]any{"spec": badSpec}, 400)
		if code(denied) != "RESOURCE_OWNER" {
			t.Fatalf("expected RESOURCE_OWNER when reporter tried attaching %s, got %+v", targetDB, denied)
		}
	}

	// Invoicer itself CAN attach to its own restored DB!
	okSpec := project()
	okSpec.Name = "invoicer"
	okSpec.Swarm = "billing"
	okSpec.Route = "invoicer.example.com"
	okSpec.Dependencies = map[string]model.Dependency{
		"restored": {Type: "postgres", Source: "existing", Instance: "invoicer-db-restored"},
	}
	okSpec.Bindings = map[string]string{"DATABASE_URL": "restored.url"}
	req("POST", "/v1/plans", map[string]any{"spec": okSpec}, 200)
}
