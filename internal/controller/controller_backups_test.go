package controller

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"hostlier/internal/model"
	"hostlier/internal/recovery"
	"hostlier/internal/store"
)

type memoryTypedObjects struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func newMemoryTypedObjects() *memoryTypedObjects {
	return &memoryTypedObjects{objects: map[string][]byte{}}
}

func (m *memoryTypedObjects) Put(_ context.Context, key string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.objects["db/"+key]; exists {
		return errors.New("object exists")
	}
	m.objects["db/"+key] = append([]byte(nil), data...)
	return nil
}

func (m *memoryTypedObjects) Get(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.objects["db/"+key]
	if !ok {
		return nil, errors.New("not found")
	}
	return append([]byte(nil), v...), nil
}

func (m *memoryTypedObjects) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, "db/"+key)
	return nil
}

func (m *memoryTypedObjects) List(_ context.Context) ([]string, error) {
	return nil, nil
}

func (m *memoryTypedObjects) PutTypedStream(_ context.Context, ns, ext, key string, body io.ReadSeeker, _ int64) error {
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	full := ns + "/" + key + ext
	if _, exists := m.objects[full]; exists {
		return errors.New("object already exists")
	}
	m.objects[full] = data
	return nil
}

func (m *memoryTypedObjects) GetTypedStream(_ context.Context, ns, ext, key string) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.objects[ns+"/"+key+ext]
	if !ok {
		return nil, errors.New("not found")
	}
	return io.NopCloser(bytes.NewReader(append([]byte(nil), v...))), nil
}

func (m *memoryTypedObjects) DeleteTyped(_ context.Context, ns, ext, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, ns+"/"+key+ext)
	return nil
}

func (m *memoryTypedObjects) ListTyped(_ context.Context, ns, ext string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	prefix := ns + "/"
	var out []string
	for k := range m.objects {
		if len(k) > len(prefix)+len(ext) && k[:len(prefix)] == prefix && k[len(k)-len(ext):] == ext {
			out = append(out, k[len(prefix):len(k)-len(ext)])
		}
	}
	return out, nil
}

func TestAutomatedOffsiteControllerBackupsAndRestore(t *testing.T) {
	now := time.Now().Add(-6 * time.Hour)
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	objects := newMemoryTypedObjects()
	dest := &recovery.Destination{
		ID:       "offsite",
		Endpoint: "https://s3.example.test",
		Region:   "us-east-1",
		Bucket:   "ctrl-backups",
		Prefix:   "prod",
		Key:      key,
		Objects:  objects,
	}

	dir := t.TempDir()
	c, err := New(Options{
		StateDir:             dir,
		Config:               model.ServerConfig{Version: 1, Domains: []string{"example.com"}},
		Runtime:              &recordingRuntime{},
		Hostname:             "ctrl.example.com",
		Now:                  func() time.Time { return now },
		RecoveryDestinations: map[string]*recovery.Destination{"offsite": dest},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer closeController(t, c)

	// Store an encrypted secret to prove the offsite snapshot preserves secret.key + state.db cleanly.
	status, out := call(t, c, true, "PUT", "/v1/secrets/api-key", map[string]any{"value": "super-secret-value", "requestId": "req-1"}, "")
	if status != 200 {
		t.Fatalf("secret upload failed: %d %+v", status, out)
	}

	// Create recurring offsite controller backup policy (retain=2).
	status, pol := call(t, c, true, "POST", "/v1/backup-policies", map[string]any{
		"name":                   "ctrl-hourly",
		"targetKind":             "controller",
		"resource":               "@controller",
		"destination":            "offsite",
		"destinationFingerprint": dest.Fingerprint(),
		"everySeconds":           3600,
		"retain":                 2,
	}, "")
	if status != 200 || pol["targetKind"] != "controller" {
		t.Fatalf("controller backup policy creation failed: %d %+v", status, pol)
	}

	// Run 3 scheduled ticks while the controller stays running — should prune to 2 objects in S3.
	for i := 0; i < 3; i++ {
		now = now.Add(2 * time.Hour)
		c.scheduleBackups()
		c.mu.Lock()
		var jobID string
		for id, j := range c.state.RecoveryJobs {
			if j.Kind == "controller-backup" && (j.Status == "queued" || j.Status == "running") {
				jobID = id
			}
		}
		c.mu.Unlock()
		if jobID == "" {
			t.Fatalf("tick %d did not queue a controller-backup job", i)
		}
		waitRecoveryJobSucceeded(t, c, jobID)
	}

	// List controller objects via gRPC/HTTP route: must show exactly 2 retained controller objects.
	status, listed := call(t, c, true, "GET", "/v1/backup-destinations/offsite/controller-objects", nil, "")
	if status != 200 {
		t.Fatalf("controller-objects list failed: %d %+v", status, listed)
	}
	objs := listed["objects"].([]any)
	if len(objs) != 2 {
		t.Fatalf("expected 2 retained offsite controller backups, got %d: %+v", len(objs), objs)
	}

	// Decrypt the latest S3 controller object and restore it into a brand-new state directory.
	objID := objs[0].(string)
	rc, err := objects.GetTypedStream(context.Background(), "controller", ".hcb", objID)
	if err != nil {
		t.Fatal(err)
	}
	tarPath := filepath.Join(t.TempDir(), "downloaded.tar")
	tf, err := os.OpenFile(tarPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := recovery.OpenControllerStream(key, rc, tf)
	rc.Close()
	tf.Close()
	if err != nil || meta.ID != objID || meta.Hostname != "ctrl.example.com" {
		t.Fatalf("OpenControllerStream failed: meta=%+v err=%v", meta, err)
	}

	restoredDir := filepath.Join(t.TempDir(), "restored-ctrl")
	if err := store.Restore(tarPath, restoredDir); err != nil {
		t.Fatalf("store.Restore from offsite S3 controller backup failed: %v", err)
	}
	var recovered State
	rs, err := store.Open(restoredDir, &recovered)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	if recovered.Secrets["api-key"] == nil {
		t.Fatalf("restored controller state missing api-key secret: %+v", recovered.Secrets)
	}
}
