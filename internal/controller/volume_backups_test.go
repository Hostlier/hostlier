package controller

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"testing"
	"time"

	"hostlier/internal/model"
)

type volumeTestRuntime struct {
	swarmK3sRuntime
	volumes map[string][]byte
	actions []string
}

func (r *volumeTestRuntime) Action(_ context.Context, name, action string, _ model.ActionContext) error {
	r.actions = append(r.actions, name+":"+action)
	return nil
}

func (r *volumeTestRuntime) BackupVolumeTo(_ context.Context, app, vol string, dst io.Writer) (int64, error) {
	data := r.volumes[app+"/"+vol]
	if len(data) == 0 {
		data = []byte("tar-data-" + app + "-" + vol)
	}
	n, err := dst.Write(data)
	return int64(n), err
}

func (r *volumeTestRuntime) RestoreVolumeFrom(_ context.Context, app, vol string, src io.Reader, _ int64) error {
	data, err := io.ReadAll(src)
	if err != nil {
		return err
	}
	if r.volumes == nil {
		r.volumes = map[string][]byte{}
	}
	r.volumes[app+"/"+vol] = data
	return nil
}

// TestVolumeBackupAutoScheduleIsolationChunkExportAndRestore verifies volume backups,
// auto-backup retention, chunked gRPC download, strict per-service isolation, and stopped-app restore.
func TestVolumeBackupAutoScheduleIsolationChunkExportAndRestore(t *testing.T) {
	now := time.Now().Add(-8 * time.Hour)
	rt := &volumeTestRuntime{
		volumes: map[string][]byte{
			"invoicer/uploads": bytes.Repeat([]byte("invoicer-vol-bytes!"), 200),
			"reporter/uploads": []byte("reporter-vol-bytes!"),
		},
	}
	c, err := New(Options{
		StateDir:             t.TempDir(),
		Config:               model.ServerConfig{Version: 1, Domains: []string{"example.com"}},
		Runtime:              rt,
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
		st, out := call(t, c, true, method, path, body, "")
		if st != want {
			t.Fatalf("%s %s returned %d, want %d: %+v", method, path, st, want, out)
		}
		return out
	}

	req("POST", "/v1/swarms", map[string]any{"name": "billing"}, 200)
	deployVolApp := func(name, route string) {
		spec := project()
		spec.Name = name
		spec.Swarm = "billing"
		spec.Route = route
		spec.Volumes = map[string]model.Volume{
			"uploads": {
				Mount: "/uploads",
				Size:  "5Gi",
				Backup: &model.DependencyBackup{
					Every:  "1h",
					Retain: 2,
				},
			},
		}
		plan := req("POST", "/v1/plans", map[string]any{"spec": spec}, 200)
		op := resourceApply(t, c, plan, "deploy-"+name)
		if op["status"] != "succeeded" {
			t.Fatalf("deploy %s failed: %+v", name, op)
		}
	}
	deployVolApp("invoicer", "invoicer.example.com")
	deployVolApp("reporter", "reporter.example.com")

	// Trigger 3 auto-backup ticks -> verify retain=2 pruning.
	for i := 0; i < 3; i++ {
		now = now.Add(2 * time.Hour)
		c.scheduleBackups()
		c.mu.Lock()
		var ids []string
		for id, j := range c.state.RecoveryJobs {
			if j.Kind == "volume-backup" && (j.Status == "queued" || j.Status == "running") {
				ids = append(ids, id)
			}
		}
		c.mu.Unlock()
		if len(ids) < 2 {
			t.Fatalf("tick %d expected 2 volume-backup jobs, got %d", i, len(ids))
		}
		for _, id := range ids {
			waitRecoveryJobSucceeded(t, c, id)
		}
	}

	invVols := req("GET", "/v1/apps/invoicer/volumes/backups", nil, 200)
	invMap := invVols["backups"].(map[string]any)
	if len(invMap) != 2 {
		t.Fatalf("expected 2 retained volume backups for invoicer, got %d", len(invMap))
	}
	var invBackupID string
	for id := range invMap {
		invBackupID = id
	}

	// Chunk downloads without an approved export session are refused.
	req("GET", "/v1/apps/invoicer/volumes/backups/"+invBackupID+"/chunks?offset=0&limit=1000", nil, 403)
	sess := req("POST", "/v1/apps/invoicer/volumes/backups/"+invBackupID+"/export-sessions", map[string]any{}, 200)
	sessionID := sess["sessionId"].(string)

	// Chunked gRPC download across small 1000-byte chunks must reconstruct exact volume archive bytes.
	var reassembled bytes.Buffer
	var offset int64
	for {
		page := req("GET", "/v1/apps/invoicer/volumes/backups/"+invBackupID+"/chunks?session="+sessionID+"&offset="+itoa64(offset)+"&limit=1000", nil, 200)
		chunk, decErr := base64.StdEncoding.DecodeString(page["data"].(string))
		if decErr != nil {
			t.Fatal(decErr)
		}
		reassembled.Write(chunk)
		offset += int64(len(chunk))
		if page["done"] == true {
			break
		}
	}
	if !bytes.Equal(reassembled.Bytes(), rt.volumes["invoicer/uploads"]) {
		t.Fatalf("chunked volume export mismatch: got %d bytes, want %d", reassembled.Len(), len(rt.volumes["invoicer/uploads"]))
	}

	// Strict per-service isolation: reporter cannot open a session for or download invoicer's volume backup!
	req("POST", "/v1/apps/reporter/volumes/backups/"+invBackupID+"/export-sessions", map[string]any{}, 404)
	req("GET", "/v1/apps/reporter/volumes/backups/"+invBackupID+"/chunks?session="+sessionID+"&offset=0&limit=1000", nil, 404)
	now = time.Now()
	invoicerAPI, _, _ := pairedScopeFixture(t, c, deploymentScope{Swarm: "billing", Apps: []string{"invoicer"}, Actions: []string{model.AppsBackups}, DurationSeconds: 3600, MaxUses: 20})
	var denied map[string]any
	if err := invoicerAPI.Request(context.Background(), "GET", "/v1/apps/reporter/volumes/backups", nil, &denied); err == nil {
		t.Fatal("invoicer scoped client should be denied access to reporter volume backups")
	}

	// Restore MUST fail while application is still running.
	req("POST", "/v1/apps/invoicer/volumes/uploads/restore", map[string]any{"backupId": invBackupID}, 409)

	// Stop application, overwrite volume contents, then restore -> exact original bytes return!
	c.mu.Lock()
	c.state.Applications["invoicer"].Status = "stopped"
	c.mu.Unlock()
	rt.volumes["invoicer/uploads"] = []byte("corrupted-after-incident")

	restored := req("POST", "/v1/apps/invoicer/volumes/uploads/restore", map[string]any{"backupId": invBackupID}, 200)
	if restored["restored"] != true {
		t.Fatalf("unexpected restore response: %+v", restored)
	}
	if !bytes.Equal(rt.volumes["invoicer/uploads"], reassembled.Bytes()) {
		t.Fatalf("volume contents were not restored properly")
	}

	// Quiesced volume backup (--stop): stops running app before snapshotting and restarts it after!
	c.mu.Lock()
	c.state.Applications["invoicer"].Status = "running"
	c.mu.Unlock()
	rt.actions = nil
	quiescedRec := req("POST", "/v1/apps/invoicer/volumes/uploads/backup", map[string]any{"stop": true}, 200)
	if quiescedRec["quiesced"] != true {
		t.Fatalf("expected quiesced=true in volume backup response, got %+v", quiescedRec)
	}
	if len(rt.actions) != 2 || rt.actions[0] != "invoicer:stop" || rt.actions[1] != "invoicer:start" {
		t.Fatalf("expected stop then start around quiesced volume backup, got %v", rt.actions)
	}
	c.mu.Lock()
	afterStatus := c.state.Applications["invoicer"].Status
	c.mu.Unlock()
	if afterStatus != "running" {
		t.Fatalf("expected invoicer back in running state after quiesced backup, got %s", afterStatus)
	}
}

func itoa64(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
