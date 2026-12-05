package controller

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"hostlier/internal/client"
	"hostlier/internal/model"
)

// sshAccessProvider records host effects after authenticated approval dispatch.
type sshAccessProvider struct {
	grants, revocations, sudoRevocations, sweeps atomic.Int32
	sweepErr                                     error
	mu                                           sync.Mutex
	lastGrant                                    model.SSHAccessRequest
}

// Grant records only requests that crossed the independent approval boundary.
func (p *sshAccessProvider) Grant(_ context.Context, _ string, req model.SSHAccessRequest) (model.SSHAccess, error) {
	p.grants.Add(1)
	p.mu.Lock()
	p.lastGrant = req
	p.mu.Unlock()
	res := model.SSHAccess{User: "fixture", Sudo: req.Sudo}
	if d, err := req.SudoDuration(); err == nil && req.Sudo {
		res.SudoExpiresAt = time.Now().Add(d).UnixMilli()
	}
	return res, nil
}

// Revoke records account revocation without touching the test host.
func (p *sshAccessProvider) Revoke(context.Context, string) error { p.revocations.Add(1); return nil }

// RevokeSudo records sudo-only revocation without removing SSH access.
func (p *sshAccessProvider) RevokeSudo(context.Context, string) error {
	p.sudoRevocations.Add(1)
	return nil
}

// SweepExpiredSudo records periodic expiry sweeps.
func (p *sshAccessProvider) SweepExpiredSudo(context.Context, time.Time) error {
	p.sweeps.Add(1)
	return p.sweepErr
}

// TestManagedSSHRequiresApprovedOwner checks signed device authentication, direct-call denial and receipt replay.
func TestManagedSSHRequiresApprovedOwner(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
	defer closeController(t, c)
	provider := &sshAccessProvider{}
	c.opts.SSHAccess = provider
	scoped, _, _ := pairedFixture(t, c)
	// Scoped deployment credentials cannot even prepare an SSH account approval.
	if err := scoped.Request(context.Background(), "POST", "/v1/approvals", map[string]any{"method": "POST", "path": "/v1/controller/ssh", "body": map[string]string{"publicKey": "invalid"}}, nil); err == nil {
		t.Fatal("scoped credential requested shell access")
	}
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	paired, _, _ := pairWithKey(t, c, deploymentScope{}, pub, key)
	api, _, _ := grpcFixture(t, c, client.EncodeDeviceCredential(paired.Token, key))
	sshKey, _ := ssh.NewPublicKey(pub)
	input := model.SSHAccessRequest{PublicKey: string(ssh.MarshalAuthorizedKey(sshKey))}
	if err := api.Request(context.Background(), "POST", "/v1/controller/ssh", input, nil); err == nil {
		t.Fatal("direct SSH grant bypassed approval")
	}
	if provider.grants.Load() != 0 {
		t.Fatal("unapproved host mutation")
	}
	var approval map[string]any
	request := map[string]any{"method": "POST", "path": "/v1/controller/ssh", "body": input}
	if err := api.Request(context.Background(), "POST", "/v1/approvals", request, &approval); err != nil {
		t.Fatal(err)
	}
	// Exercise each independent SSH input or selection case.
	for i := 0; i < 2; i++ {
		var result model.SSHAccess
		if err := api.Request(context.Background(), "POST", "/v1/approvals/"+approval["id"].(string)+"/execute", map[string]any{}, &result); err != nil {
			t.Fatal(err)
		}
		if result.User != "fixture" {
			t.Fatal(result)
		}
	}
	if provider.grants.Load() != 1 {
		t.Fatal("replayed account creation")
	}
	checkSSHRevocation(t, api, provider)
}

// checkSSHRevocation exercises revocation through the same retained approval protocol.
func checkSSHRevocation(t *testing.T, api *client.Client, provider *sshAccessProvider) {
	t.Helper()
	var revoked map[string]any
	if err := api.Request(context.Background(), "POST", "/v1/approvals", map[string]any{"method": "DELETE", "path": "/v1/controller/ssh", "body": map[string]any{}}, &revoked); err != nil {
		t.Fatal(err)
	}
	if err := api.Request(context.Background(), "POST", "/v1/approvals/"+revoked["id"].(string)+"/execute", map[string]any{}, nil); err != nil {
		t.Fatal(err)
	}
	if provider.revocations.Load() != 1 {
		t.Fatal("revocation not dispatched")
	}
}

// TestManagedSSHSudoApprovalReviewAndRevoke verifies bounded sudo review, execution, validation and sudo-only revocation.
func TestManagedSSHSudoApprovalReviewAndRevoke(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, time.Now)
	defer closeController(t, c)
	provider := &sshAccessProvider{}
	c.opts.SSHAccess = provider

	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	paired, _, _ := pairWithKey(t, c, deploymentScope{}, pub, key)
	api, _, _ := grpcFixture(t, c, client.EncodeDeviceCredential(paired.Token, key))
	sshKey, _ := ssh.NewPublicKey(pub)
	pubStr := string(ssh.MarshalAuthorizedKey(sshKey))

	// Invalid duration bounds or duration without sudo must be rejected before approval creation.
	for _, bad := range []model.SSHAccessRequest{
		{PublicKey: pubStr, Sudo: true, SudoDurationSeconds: 30},
		{PublicKey: pubStr, Sudo: true, SudoDurationSeconds: 48 * 3600},
		{PublicKey: pubStr, Sudo: false, SudoDurationSeconds: 1800},
	} {
		if err := api.Request(context.Background(), "POST", "/v1/approvals", map[string]any{"method": "POST", "path": "/v1/controller/ssh", "body": bad}, nil); err == nil {
			t.Fatalf("expected invalid sudo request %+v to fail", bad)
		}
	}

	// Valid bounded sudo request produces an explicit elevated-privilege review.
	req := model.SSHAccessRequest{PublicKey: pubStr, Sudo: true, SudoDurationSeconds: 1800}
	var approval map[string]any
	if err := api.Request(context.Background(), "POST", "/v1/approvals", map[string]any{"method": "POST", "path": "/v1/controller/ssh", "body": req}, &approval); err != nil {
		t.Fatalf("sudo approval creation failed: %v", err)
	}
	reviewBytes, _ := json.Marshal(approval["review"])
	if !strings.Contains(string(reviewBytes), "temporary passwordless sudo (root) for 30m0s") {
		t.Fatalf("expected elevated privilege review text, got %s", string(reviewBytes))
	}

	var result model.SSHAccess
	if err := api.Request(context.Background(), "POST", "/v1/approvals/"+approval["id"].(string)+"/execute", map[string]any{}, &result); err != nil {
		t.Fatalf("sudo approval execution failed: %v", err)
	}
	if !result.Sudo || result.SudoExpiresAt == 0 {
		t.Fatalf("expected sudo grant response, got %+v", result)
	}
	provider.mu.Lock()
	gotReq := provider.lastGrant
	provider.mu.Unlock()
	if !gotReq.Sudo || gotReq.SudoDurationSeconds != 1800 {
		t.Fatalf("unexpected grant request: %+v", gotReq)
	}

	// Sudo-only revocation dispatches RevokeSudo without closing SSH access.
	var revokeApproval map[string]any
	if err := api.Request(context.Background(), "POST", "/v1/approvals", map[string]any{"method": "DELETE", "path": "/v1/controller/ssh/sudo", "body": map[string]any{}}, &revokeApproval); err != nil {
		t.Fatalf("sudo revoke approval failed: %v", err)
	}
	if err := api.Request(context.Background(), "POST", "/v1/approvals/"+revokeApproval["id"].(string)+"/execute", map[string]any{}, nil); err != nil {
		t.Fatalf("sudo revoke execution failed: %v", err)
	}
	if provider.sudoRevocations.Load() != 1 || provider.revocations.Load() != 0 {
		t.Fatalf("expected 1 sudo revocation and 0 full revocations, got sudo=%d full=%d", provider.sudoRevocations.Load(), provider.revocations.Load())
	}

	// Concurrent expiry sweeps (including error logging) and status reads must be race-free.
	errProvider := &sshAccessProvider{sweepErr: errors.New("simulated sweep error")}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			c.sweepExpiredSSHSudo(errProvider)
		}()
		go func() {
			defer wg.Done()
			_ = api.Request(context.Background(), "GET", "/v1/status", nil, nil)
		}()
	}
	wg.Wait()
	if errProvider.sweeps.Load() != 8 {
		t.Fatalf("expected 8 sweep runs, got %d", errProvider.sweeps.Load())
	}
}
