package cloudsdk

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type fakeJobRunner struct {
	*fakeRunner
	requests       [][]byte
	job            Job
	loseResponse   bool
	terminalStatus string
}

func (r *fakeJobRunner) SubmitJob(_ context.Context, body json.RawMessage) (Job, error) {
	r.requests = append(r.requests, append([]byte(nil), body...))
	var request jobRequest
	if err := json.Unmarshal(body, &request); err != nil {
		return Job{}, err
	}
	if r.job.ID == "" {
		r.job = Job{ID: "job-one", Name: request.Name, Action: request.Action, BundleDigest: request.BundleDigest, Status: "queued", Phase: "queued"}
		r.deployed, _ = clone(request.Spec)
		if r.deployed != nil {
			image := "ghcr.io/acme/tool@sha256:" + strings.Repeat("b", 64)
			r.deployed["image"] = image
			if source, ok := r.deployed["source"].(map[string]any); ok {
				source["image"] = image
			}
		}
	}
	if r.loseResponse {
		r.loseResponse = false
		return Job{}, errors.New("lost acceptance response")
	}
	return r.job, nil
}
func (r *fakeJobRunner) GetJob(context.Context, string) (Job, error) { return r.job, nil }
func (r *fakeJobRunner) WatchJob(ctx context.Context, _ string, observe func(Job) error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	r.job.Status = "succeeded"
	if r.terminalStatus != "" {
		r.job.Status = r.terminalStatus
		r.job.Error = &JobError{Code: "TEST_FAILURE", Message: "test failure"}
	}
	if r.job.Action != "purge" {
		r.job.Application = &ApplicationStatus{Name: r.job.Name, Status: "running", URL: "https://acme.apps.example.com", Spec: r.deployed}
	}
	return observe(r.job)
}

func TestSDKJobsRecoverLostAcceptanceAndReopen(t *testing.T) {
	client, fake, root := testClient(t)
	runner := &fakeJobRunner{fakeRunner: fake, loseResponse: true}
	client.runner = runner
	ctx := context.Background()
	input := CreateOptions{Name: "acme-app", Route: "acme.apps.example.com", Secrets: map[string]string{"API_KEY": "secret://customer-key"}}
	if _, err := client.SubmitEnsure(ctx, input, "stable-request"); err == nil {
		t.Fatal("expected lost response")
	}
	if _, err := client.Create(ctx, input); err == nil {
		t.Fatal("blocking mutation ignored pending job")
	}
	reopened, err := Open(Options{BundlePath: filepath.Join(root, "vendor.hostlier"), StateDirectory: client.state, Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	job, err := reopened.SubmitEnsure(ctx, input, "stable-request")
	if err != nil {
		t.Fatal(err)
	}
	if len(runner.requests) != 2 || string(runner.requests[0]) != string(runner.requests[1]) {
		t.Fatal("retry changed wire intent")
	}
	if strings.Contains(string(runner.requests[0]), "secret://") {
		t.Fatal("unlowered controller secret binding")
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := reopened.WaitJob(cancelCtx, job.ID); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(client.state, input.Name, "pending.json")); err != nil {
		t.Fatal("cancelled observation lost pending intent", err)
	}
	if _, err := reopened.WaitJob(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.Ensure(ctx, input); err != nil {
		t.Fatal("async create lost original create intent", err)
	}
	if _, err := reopened.SubmitEnsure(ctx, input, "stable-request"); err != nil {
		t.Fatal("completed retry changed request", err)
	}
	if _, err := os.Stat(filepath.Join(client.state, input.Name, "pending.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("completed retry recreated pending change", err)
	}
	input.Environment = map[string]string{"CHANGED": "true"}
	if _, err := reopened.SubmitEnsure(ctx, input, "stable-request"); err == nil {
		t.Fatal("reused request ID for different intent")
	}
}

func TestSDKJobWaitRetainsUncertainAndClearsRejectedIntent(t *testing.T) {
	for _, status := range []string{"failed", "needs_attention"} {
		t.Run(status, func(t *testing.T) {
			client, fake, _ := testClient(t)
			runner := &fakeJobRunner{fakeRunner: fake, terminalStatus: status}
			client.runner = runner
			job, err := client.SubmitEnsure(context.Background(), CreateOptions{Name: "acme-app", Route: "acme.apps.example.com"}, "request-one")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.WaitJob(context.Background(), job.ID); err == nil {
				t.Fatal("failed job returned success")
			}
			_, err = os.Stat(filepath.Join(client.state, "acme-app", "pending.json"))
			if status == "failed" && !errors.Is(err, os.ErrNotExist) {
				t.Fatal("definitive rejection blocked new intent", err)
			}
			if status == "needs_attention" && err != nil {
				t.Fatal("uncertain intent was discarded", err)
			}
		})
	}
}

func TestSDKJobFinalizationRejectsDriftAndWrongBundle(t *testing.T) {
	client, fake, _ := testClient(t)
	runner := &fakeJobRunner{fakeRunner: fake}
	client.runner = runner
	job, err := client.SubmitEnsure(context.Background(), CreateOptions{Name: "acme-app", Route: "acme.apps.example.com"}, "create")
	if err != nil {
		t.Fatal(err)
	}
	other := *client
	other.digest = strings.Repeat("c", 64)
	if _, err := other.WaitJob(context.Background(), job.ID); err == nil {
		t.Fatal("wrong bundle finalized job")
	}
	runner.job.Application = &ApplicationStatus{Name: job.Name, Spec: map[string]any{"name": job.Name, "image": "ghcr.io/acme/tool@sha256:" + strings.Repeat("a", 64)}}
	runner.job.Status = "succeeded"
	if err := client.finalizeJob(context.Background(), runner.job); err == nil {
		t.Fatal("snapshot mismatch was adopted")
	}
}

func TestSDKInstanceLockReleasedOnCrash(t *testing.T) {
	const childEnv = "HOSTLIER_JOB_LOCK_CHILD"
	if path := os.Getenv(childEnv); path != "" {
		unlock, err := lockInstance(path)
		if err != nil {
			os.Exit(20)
		}
		_ = unlock
		os.Exit(0) // Deliberately skip cleanup, as with a crashed Registry worker.
	}
	path := filepath.Join(t.TempDir(), "lock")
	command := exec.Command(os.Args[0], "-test.run=^TestSDKInstanceLockReleasedOnCrash$")
	command.Env = append(os.Environ(), childEnv+"="+path)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	unlock, err := lockInstance(path)
	if err != nil {
		t.Fatal("crashed process left its lock held", err)
	}
	defer unlock()
	if release, err := lockInstance(path); err == nil {
		release()
		t.Fatal("concurrent mutation acquired the same lock")
	}
}
