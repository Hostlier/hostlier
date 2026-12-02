package controllercmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hostlier/internal/controller"
	"hostlier/internal/model"
	"hostlier/internal/recovery"
	"hostlier/internal/store"
)

// TestControllerRecoverDryRunAndInstall exercises single-command VPS recovery preview,
// metadata restore, staged config reinstallation, and DB/volume recovery plan generation.
func TestControllerRecoverDryRunAndInstall(t *testing.T) {
	source := t.TempDir()
	state := controller.State{
		Version:  3,
		Hostname: "prod.example.com",
		Applications: map[string]*controller.Application{
			"invoicer": {
				Deployment: model.Deployment{Name: "invoicer", Status: "running"},
				Spec: model.Project{
					Version: 2,
					Name:    "invoicer",
					Volumes: map[string]model.Volume{"uploads": {Mount: "/uploads", Size: "5Gi"}},
				},
			},
		},
		Resources: map[string]*controller.ResourceRecord{
			"invoicer-db": {
				OwnerApplication: "invoicer",
				Resource:         model.Resource{Name: "invoicer-db", Type: "postgres", Status: "running"},
				Spec:             model.ResourceSpec{Name: "invoicer-db", Type: "postgres", Storage: "10Gi"},
			},
		},
		Backups: map[string]controller.BackupRecord{
			"bkp-db-1": {ID: "bkp-db-1", Name: "invoicer-db", Type: "postgres", CreatedAt: 1000, Size: 512, OwnerApplication: "invoicer"},
		},
		VolumeBackups: map[string]controller.VolumeBackupRecord{
			"bkp-vol-1": {ID: "bkp-vol-1", Application: "invoicer", Volume: "uploads", CreatedAt: 2000, Size: 1024},
		},
	}
	w, err := store.Open(source, &state)
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Save(state); err != nil {
		t.Fatal(err)
	}
	w.Close()

	bundle := filepath.Join(t.TempDir(), "controller.tar")
	if err = store.Export(source, bundle, ""); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(t.TempDir(), "recovered-state")
	settingsDst := filepath.Join(t.TempDir(), "etc-hostlier")
	caddyDst := filepath.Join(t.TempDir(), "var-lib-caddy")

	// 1. Dry-run verifies archive and previews plan without creating target directory.
	var dryOut bytes.Buffer
	if err = Run(context.Background(), []string{
		"controller", "recover", "--input", bundle, "--state-dir", target, "--dry-run",
	}, bytes.NewReader(nil), &dryOut, &dryOut); err != nil {
		t.Fatalf("recover --dry-run failed: %v (%s)", err, dryOut.String())
	}
	if _, statErr := os.Stat(target); !os.IsNotExist(statErr) {
		t.Fatal("dry-run must not create destination state directory")
	}
	var dryReport recoveryPlanReport
	if err = json.Unmarshal(dryOut.Bytes(), &dryReport); err != nil || !dryReport.DryRun || dryReport.SourceStateDir != source {
		t.Fatalf("unexpected dry-run report: err=%v raw=%s", err, dryOut.String())
	}

	// 2. Apply recovery with --source-stopped and --install-config.
	var applyOut bytes.Buffer
	if err = Run(context.Background(), []string{
		"controller", "recover",
		"--input", bundle,
		"--state-dir", target,
		"--source-stopped",
		"--install-config",
		"--settings-root", settingsDst,
		"--caddy-root", caddyDst,
	}, bytes.NewReader(nil), &applyOut, &applyOut); err != nil {
		t.Fatalf("recover apply failed: %v (%s)", err, applyOut.String())
	}
	var report recoveryPlanReport
	if err = json.Unmarshal(applyOut.Bytes(), &report); err != nil {
		t.Fatalf("failed to parse recover JSON: %v (%s)", err, applyOut.String())
	}
	if report.DryRun || !report.InstalledConfig || len(report.Applications) != 1 || len(report.Databases) != 1 || len(report.Volumes) != 1 {
		t.Fatalf("unexpected recovery report: %+v", report)
	}
	if report.Databases[0].LatestBackupID != "bkp-db-1" || report.Volumes[0].LatestBackupID != "bkp-vol-1" {
		t.Fatalf("expected latest DB and volume backup IDs in recovery report, got %+v", report)
	}
}

type fakeTypedStore struct {
	items map[string][]byte
	mods  map[string]int64
}

func (f *fakeTypedStore) PutTypedStream(_ context.Context, _, _, key string, body io.ReadSeeker, _ int64) error {
	b, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	f.items[key] = b
	return nil
}
func (f *fakeTypedStore) GetTypedStream(_ context.Context, _, _, key string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(f.items[key])), nil
}
func (f *fakeTypedStore) DeleteTyped(_ context.Context, _, _, key string) error {
	delete(f.items, key)
	return nil
}
func (f *fakeTypedStore) ListTyped(_ context.Context, _, _ string) ([]string, error) {
	var out []string
	for k := range f.items {
		out = append(out, k)
	}
	return out, nil
}
func (f *fakeTypedStore) ListTypedInfo(_ context.Context, _, _ string) ([]recovery.TypedObjectInfo, error) {
	var out []recovery.TypedObjectInfo
	for k, b := range f.items {
		out = append(out, recovery.TypedObjectInfo{Key: k, LastModified: f.mods[k], Size: int64(len(b))})
	}
	return out, nil
}

// TestSelectLatestControllerObjectByTimestamp verifies --from-s3 latest chooses the newest backup
// by timestamp and authenticated CreatedAt rather than lexicographical random hex IDs.
func TestSelectLatestControllerObjectByTimestamp(t *testing.T) {
	key := bytes.Repeat([]byte{0x42}, 32)
	payload := []byte("tar-archive-payload")
	sum := sha256.Sum256(payload)
	shaHex := hex.EncodeToString(sum[:])

	olderHighID := strings.Repeat("f", 64)
	newerLowID := strings.Repeat("0", 64)

	seal := func(id string, createdAt int64) []byte {
		var buf bytes.Buffer
		err := recovery.SealControllerStream(key, recovery.ControllerBundleMeta{
			ID:             id,
			Hostname:       "prod.example.com",
			StateDirectory: "/var/lib/hostlier",
			CreatedAt:      createdAt,
			SHA256:         shaHex,
			Size:           int64(len(payload)),
		}, bytes.NewReader(payload), &buf)
		if err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	// Case 1: S3 LastModified timestamps distinguish olderHighID (t=1000) vs newerLowID (t=5000).
	st := &fakeTypedStore{
		items: map[string][]byte{
			olderHighID: seal(olderHighID, 1000),
			newerLowID:  seal(newerLowID, 5000),
		},
		mods: map[string]int64{
			olderHighID: 1000,
			newerLowID:  5000,
		},
	}
	got, err := selectLatestControllerObject(context.Background(), st, key)
	if err != nil || got != newerLowID {
		t.Fatalf("expected newerLowID %s, got %s (err=%v)", newerLowID, got, err)
	}

	// Case 2: Tied S3 LastModified timestamps fall back to authenticated envelope CreatedAt.
	st.mods[olderHighID] = 5000
	st.mods[newerLowID] = 5000
	got, err = selectLatestControllerObject(context.Background(), st, key)
	if err != nil || got != newerLowID {
		t.Fatalf("expected newerLowID %s via CreatedAt tie-break, got %s (err=%v)", newerLowID, got, err)
	}
}

// TestInstallStagedTreeConfinesSymlinksAndStagingDir verifies escaping/absolute symlinks are rejected
// and private recovery staging files are created next to targetStateDir instead of /tmp.
func TestInstallStagedTreeConfinesSymlinksAndStagingDir(t *testing.T) {
	// 1. Confined relative symlink succeeds when allowLinks=true, fails when allowLinks=false.
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "archive"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "live"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "archive", "cert.pem"), []byte("cert"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../archive/cert.pem", filepath.Join(src, "live", "cert.pem")); err != nil {
		t.Fatal(err)
	}
	dstAllowed := filepath.Join(t.TempDir(), "etc-hostlier")
	if err := installStagedTree(src, dstAllowed, true, ""); err != nil {
		t.Fatalf("confined relative symlink should be allowed: %v", err)
	}
	dstForbidden := filepath.Join(t.TempDir(), "caddy")
	if err := installStagedTree(src, dstForbidden, false, ""); err == nil {
		t.Fatal("symlinks must be rejected when allowLinks=false")
	}

	// 2. Escaping relative symlink and absolute symlink must be rejected even when allowLinks=true.
	badRel := t.TempDir()
	if err := os.Symlink("../../outside", filepath.Join(badRel, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := installStagedTree(badRel, filepath.Join(t.TempDir(), "dst1"), true, ""); err == nil {
		t.Fatal("escaping relative symlink must be rejected")
	}
	badAbs := t.TempDir()
	if err := os.Symlink("/etc/passwd", filepath.Join(badAbs, "abs")); err != nil {
		t.Fatal(err)
	}
	if err := installStagedTree(badAbs, filepath.Join(t.TempDir(), "dst2"), true, ""); err == nil {
		t.Fatal("absolute symlink must be rejected")
	}

	// 3. Staging file lives inside filepath.Dir(targetStateDir), not /tmp.
	parent := t.TempDir()
	target := filepath.Join(parent, "hostlier")
	f, path, cleanup, err := privateRecoveryStageFile(target, false)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if !strings.HasPrefix(path, parent+string(os.PathSeparator)) {
		cleanup()
		t.Fatalf("expected staging file under %s, got %s", parent, path)
	}
	cleanup()
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatal("cleanup did not remove staging directory")
	}
}
