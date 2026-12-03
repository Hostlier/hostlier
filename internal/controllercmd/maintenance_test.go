package controllercmd

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"hostlier/internal/client"
	"hostlier/internal/controller"
	"hostlier/internal/installer"
	"hostlier/internal/model"
)

// maintenanceFixture stages harmless payloads using the real durable receipt implementation.
func maintenanceFixture(t *testing.T) (*serverMaintenance, *int) {
	t.Helper()
	m := newServerMaintenance(t.TempDir(), "/etc/hostlier/config.yaml")
	m.executable = filepath.Join(t.TempDir(), "source")
	if err := os.WriteFile(m.executable, []byte("original executable"), 0700); err != nil {
		t.Fatal(err)
	}
	m.checkHost = func(string) error { return nil }
	m.active = func(context.Context, string) (bool, error) { return true, nil }
	calls := new(int)
	m.schedule = func(context.Context, string, string, string) error { *calls++; return nil }
	m.prepare = func(_ context.Context, r *controllerUpdateRecord, dir string) error {
		if err := os.WriteFile(filepath.Join(dir, "hostlier-controller"), []byte("verified release"), 0700); err != nil {
			return err
		}
		r.TargetSHA256, _ = maintenanceHash(filepath.Join(dir, "hostlier-controller"))
		r.Plan.Version = "v1.2.3"
		r.Plan.Runtime = "docker"
		r.InstallerFingerprint = "reviewed-installer"
		return nil
	}
	return m, calls
}

// reviewedUpdate creates a concrete actor-bound fixture review using production staging logic.
func reviewedUpdate(t *testing.T, m *serverMaintenance) model.ControllerUpdateRequest {
	t.Helper()
	plan, err := m.PreviewUpdate(context.Background(), "owner", 7)
	if err != nil {
		t.Fatal(err)
	}
	return model.ControllerUpdateRequest{ID: plan.ID, Fingerprint: plan.Fingerprint, RequestID: client.RequestID()}
}

// TestRemoteUpdateReviewBinding rejects every substitution before scheduling privileged work.
func TestRemoteUpdateReviewBinding(t *testing.T) {
	cases := []string{"actor", "generation", "fingerprint", "expired", "request-id", "payload", "record"}
	for _, kind := range cases {
		t.Run(kind, func(t *testing.T) {
			m, calls := maintenanceFixture(t)
			input := reviewedUpdate(t, m)
			actor, generation := "owner", int64(7)
			dir, _ := m.stagePath(input.ID)
			actor, generation = substituteUpdateReview(t, m, dir, kind, &input, actor, generation)
			if _, err := m.StartUpdate(context.Background(), actor, generation, input); err == nil {
				t.Fatal("accepted substituted update")
			}
			if *calls != 0 {
				t.Fatal("scheduled rejected update")
			}
		})
	}
}

// substituteUpdateReview alters one independent trust binding before the scheduling attempt.
func substituteUpdateReview(t *testing.T, m *serverMaintenance, dir, kind string, input *model.ControllerUpdateRequest, actor string, generation int64) (string, int64) {
	t.Helper()
	// Alter only the trust binding selected by this fixture.
	switch kind {
	case "actor":
		actor = "other"
	case "generation":
		generation++
	case "fingerprint":
		input.Fingerprint = "substituted"
	case "expired":
		m.now = func() time.Time { return time.Now().Add(time.Hour) }
	case "request-id":
		input.RequestID = "../../unsafe"
	case "payload":
		_ = os.WriteFile(filepath.Join(dir, "hostlier-controller"), []byte("changed"), 0700)
	case "record":
		r, _ := readControllerUpdate(dir)
		r.Plan.Runtime = "k3s"
		_ = saveControllerUpdate(dir, r)
	}
	return actor, generation
}

// TestRemoteUpdateDurableReceipt verifies a consumed plan cannot launch twice after daemon restart.
func TestRemoteUpdateDurableReceipt(t *testing.T) {
	m, calls := maintenanceFixture(t)
	input := reviewedUpdate(t, m)
	job, err := m.StartUpdate(context.Background(), "owner", 7, input)
	if err != nil || job.Status != "queued" || *calls != 1 {
		t.Fatal(job, err, *calls)
	}
	restarted := newServerMaintenance(m.stateDir, m.configPath)
	restarted.active = m.active
	restarted.schedule = func(context.Context, string, string, string) error { t.Fatal("replayed schedule"); return nil }
	again, err := restarted.StartUpdate(context.Background(), "owner", 99, input)
	if err != nil || !reflect.DeepEqual(job, again) {
		t.Fatal(again, err)
	}
	if _, err := restarted.UpdateStatus(context.Background(), "other", input.ID); err == nil {
		t.Fatal("foreign receipt disclosed")
	}
	input.RequestID = client.RequestID()
	if _, err := restarted.StartUpdate(context.Background(), "owner", 7, input); err == nil {
		t.Fatal("consumed plan accepted new intent")
	}
}

// TestRemoteUpdateLostRunnerNeverReplays verifies queued jobs become explicit interrupted receipts.
func TestRemoteUpdateLostRunnerNeverReplays(t *testing.T) {
	m, calls := maintenanceFixture(t)
	input := reviewedUpdate(t, m)
	if _, err := m.StartUpdate(context.Background(), "owner", 7, input); err != nil {
		t.Fatal(err)
	}
	m.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	m.active = func(context.Context, string) (bool, error) { return false, nil }
	job, err := m.UpdateStatus(context.Background(), "owner", input.ID)
	if err != nil || job.Status != "interrupted" || job.Error == nil || *calls != 1 {
		t.Fatal(job, err)
	}
}

// TestRemoteUpdateSchedulingFailureIsRetained verifies a failed launch cannot be implicitly retried.
func TestRemoteUpdateSchedulingFailureIsRetained(t *testing.T) {
	m, _ := maintenanceFixture(t)
	input := reviewedUpdate(t, m)
	m.schedule = func(context.Context, string, string, string) error { return errors.New("private diagnostics") }
	job, err := m.StartUpdate(context.Background(), "owner", 7, input)
	if err != nil || job.Status != "failed" || strings.Contains(job.Error.Message, "private diagnostics") {
		t.Fatal(job, err)
	}
	again, err := m.StartUpdate(context.Background(), "owner", 7, input)
	if err != nil || !reflect.DeepEqual(job, again) {
		t.Fatal(again, err)
	}
}

// TestControllerUpdateRunnerRecovery verifies stop/install/start ordering and independent cleanup after cancellation.
func TestControllerUpdateRunnerRecovery(t *testing.T) {
	for _, kind := range []string{"success", "installer-failure", "stale", "cancelled"} {
		t.Run(kind, func(t *testing.T) { testUpdateRunner(t, kind) })
	}
}

// testUpdateRunner drives a real durable job across the fixed service boundary with harmless fakes.
func testUpdateRunner(t *testing.T, kind string) {
	m, _ := maintenanceFixture(t)
	input := reviewedUpdate(t, m)
	if _, err := m.StartUpdate(context.Background(), "owner", 7, input); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := []string{}
	deps := fixtureUpdateRunner(t, kind, input.ID, cancel, &calls)
	dir, _ := m.stagePath(input.ID)
	err := executeControllerUpdate(ctx, m.stateDir, dir, deps)
	if (err == nil) != (kind == "success") {
		t.Fatal(err)
	}
	want := []string{"stop", "install", "start"}
	if kind == "stale" {
		want = []string{"stop", "start"}
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatal(calls)
	}
	receipt, readErr := m.UpdateStatus(context.Background(), "owner", input.ID)
	if readErr != nil || updatePending(receipt.Status) {
		t.Fatal(receipt, readErr)
	}
	if _, err := os.Stat(filepath.Join(dir, "runner")); err != nil {
		t.Fatal("old runner lost", err)
	}
	if err := executeControllerUpdate(context.Background(), m.stateDir, dir, deps); err == nil {
		t.Fatal("terminal runner replayed")
	}
}

// fixtureUpdateRunner isolates controlled service and installer outcomes from receipt assertions.
func fixtureUpdateRunner(t *testing.T, kind, id string, cancel context.CancelFunc, calls *[]string) updateRunnerDependencies {
	t.Helper()
	deps := updateRunnerDependencies{}
	deps.service = func(ctx context.Context, action string) error {
		if action == "start" && ctx.Err() != nil {
			t.Fatal("recovery used cancelled context")
		}
		*calls = append(*calls, action)
		return nil
	}
	deps.snapshot = func(_ string, state *controller.State) error {
		state.Generation = 7
		state.ControllerUpdateID = id
		if kind == "stale" {
			state.Generation++
		}
		return nil
	}
	deps.install = func(ctx context.Context, _ string, r controllerUpdateRecord, _ io.Writer) error {
		*calls = append(*calls, "install")
		if r.InstallerFingerprint != "reviewed-installer" {
			t.Fatal("unbound installation")
		}
		if kind == "cancelled" {
			cancel()
			return ctx.Err()
		}
		if kind == "installer-failure" {
			return errors.New("secret subprocess diagnostic")
		}
		return nil
	}
	return deps
}

// TestInitReviewedFingerprintRejectsChangedPlan verifies the target release checks before any installation mutation.
func TestInitReviewedFingerprintRejectsChangedPlan(t *testing.T) {
	deps := initDependencies{executable: "/fixture/controller", inspect: func(context.Context, installer.Options) (installer.Plan, error) {
		return installer.Plan{Supported: true, Fingerprint: "new-host-facts"}, nil
	}, apply: func(context.Context, installer.Plan, installer.ApplyOptions) error {
		t.Fatal("stale plan applied")
		return nil
	}}
	err := runInit(context.Background(), []string{"--approved-fingerprint", "previous-review", "--yes"}, strings.NewReader(""), io.Discard, io.Discard, deps)
	assertInitError(t, err, "STALE_PLAN")
}

// TestUpdateNetworkInspectionDoesNotBlockReceipts verifies staging never indirectly locks controller dispatch.
func TestUpdateNetworkInspectionDoesNotBlockReceipts(t *testing.T) {
	m, _ := maintenanceFixture(t)
	input := reviewedUpdate(t, m)
	started, release := make(chan struct{}), make(chan struct{})
	prepare := m.prepare
	m.prepare = func(ctx context.Context, r *controllerUpdateRecord, dir string) error {
		close(started)
		<-release
		return prepare(ctx, r, dir)
	}
	done := make(chan error, 1)
	go func() { _, err := m.PreviewUpdate(context.Background(), "owner", 7); done <- err }()
	<-started
	reviewed := make(chan error, 1)
	go func() { _, err := m.ReviewUpdate(context.Background(), "owner", 7, input); reviewed <- err }()
	// Bound the observation so lock retention becomes an explicit test failure.
	select {
	case err := <-reviewed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		close(release)
		t.Fatal("release download blocked approval dispatch")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// TestUpdatePreviewStagingLimit verifies abandoned reviews cannot fill the controller filesystem indefinitely.
func TestUpdatePreviewStagingLimit(t *testing.T) {
	m, _ := maintenanceFixture(t)
	for i := 0; i < 3; i++ {
		reviewedUpdate(t, m)
	}
	if _, err := m.PreviewUpdate(context.Background(), "owner", 7); err == nil {
		t.Fatal("unbounded staged releases")
	}
	m.now = func() time.Time { return time.Now().Add(time.Hour) }
	reviewedUpdate(t, m)
	entries, err := os.ReadDir(filepath.Join(m.stateDir, "controller-updates"))
	if err != nil || len(entries) != 1 {
		t.Fatal("expired reviews not reclaimed", len(entries), err)
	}
}

// TestUnknownRunnerStateRetainsReservation prevents a failed systemd query from
// reporting interruption while the independent installer may still be running.
func TestUnknownRunnerStateRetainsReservation(t *testing.T) {
	m, _ := maintenanceFixture(t)
	input := reviewedUpdate(t, m)
	// Start a real retained acceptance before simulating loss of systemd inspection.
	if _, err := m.StartUpdate(context.Background(), "owner", 7, input); err != nil {
		t.Fatal(err)
	}
	// Advance beyond the startup grace period without expiring the accepted execution.
	m.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	// Simulate a failed manager query without claiming the independent installer stopped.
	m.active = func(context.Context, string) (bool, error) { return false, errors.New("systemd unavailable") }
	job, err := m.UpdateStatus(context.Background(), "owner", input.ID)
	// Unknown unit ownership must retain queued/running status and block new mutations.
	if err != nil || !updatePending(job.Status) {
		t.Fatal(job, err)
	}
}
