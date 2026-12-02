package client

import (
	"net/http"
	"testing"
	"time"
)

// TestApprovalExecutionTimeout preserves bounded maintenance timeouts for long-running RPCs.
func TestApprovalExecutionTimeout(t *testing.T) {
	client := &Client{HTTP: &http.Client{Timeout: 30 * time.Second}}
	for _, path := range []string{"/v1/resources/db/backups", "/v1/approvals/request/execute", "/v1/artifacts/pull", "/v1/hosts/node/proxy/artifacts/pull", "/v1/apps/api/backups", "/v1/apps/api/volumes/data/backup"} {
		if client.requestTransport("POST", path).Timeout != MaintenanceRequestTimeout {
			t.Fatal("maintenance timeout lost", path)
		}
	}
	if client.requestTransport("GET", "/v1/status").Timeout != 30*time.Second {
		t.Fatal("ordinary request timeout changed")
	}
}
