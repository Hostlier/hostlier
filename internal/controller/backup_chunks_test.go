package controller

import (
	"bytes"
	"encoding/base64"
	"testing"

	"hostlier/internal/model"
)

// TestChunkedGRPCBackupExportSession verifies single-approval export sessions and
// multi-chunk retrieval over the native gRPC Controller.Command route contract.
func TestChunkedGRPCBackupExportSession(t *testing.T) {
	payload := bytes.Repeat([]byte("chunked-pg-dump-record-"), 4000) // ~92 KB
	resMgr := &swarmStreamingResources{
		name:    "docker",
		payload: map[string][]byte{"app-db": payload},
	}
	c, err := New(Options{
		StateDir:        t.TempDir(),
		Config:          model.ServerConfig{Version: 1, Domains: []string{"example.com"}},
		Runtime:         &recordingRuntime{},
		ResourceManager: resMgr,
		Hostname:        "hostlier.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer closeController(t, c)

	c.mu.Lock()
	c.state.Resources["app-db"] = &ResourceRecord{
		Resource: model.Resource{Name: "app-db", Type: "postgres", Status: "running"},
		Spec:     model.ResourceSpec{Name: "app-db", Type: "postgres", Storage: "2Gi"},
	}
	c.mu.Unlock()

	st, created := call(t, c, true, "POST", "/v1/resources/app-db/backups", nil, "")
	if st != 200 {
		t.Fatalf("backup failed: %d %+v", st, created)
	}
	backupID := created["backupId"].(string)

	// Open a single export session.
	st, sess := call(t, c, true, "POST", "/v1/backups/"+backupID+"/export-sessions", map[string]any{}, "")
	if st != 200 || sess["sessionId"] == "" {
		t.Fatalf("export-sessions failed: %d %+v", st, sess)
	}
	sessID := sess["sessionId"].(string)

	// Missing or invalid session is rejected.
	if st, _ = call(t, c, true, "GET", "/v1/backups/"+backupID+"/chunks?offset=0&limit=8192", nil, ""); st != 403 && st != 400 {
		t.Fatalf("expected error without export session, got %d", st)
	}

	// Stream all chunks in 16 KiB slices and verify exact reassembly.
	var out bytes.Buffer
	var offset int64
	chunks := 0
	for {
		st, page := call(t, c, true, "GET", "/v1/backups/"+backupID+"/chunks?session="+sessID+"&offset="+itoa64(offset)+"&limit=16384", nil, "")
		if st != 200 {
			t.Fatalf("chunk %d failed: %d %+v", chunks, st, page)
		}
		raw, err := base64.StdEncoding.DecodeString(page["data"].(string))
		if err != nil {
			t.Fatal(err)
		}
		out.Write(raw)
		offset += int64(len(raw))
		chunks++
		if page["done"] == true {
			break
		}
	}
	if chunks < 4 {
		t.Fatalf("expected multiple chunks, got %d", chunks)
	}
	if !bytes.Equal(out.Bytes(), payload) {
		t.Fatalf("chunked export payload mismatch: got %d bytes, want %d", out.Len(), len(payload))
	}
}
