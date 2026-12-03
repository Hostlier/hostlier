package controller

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hostlier/internal/model"
	"hostlier/internal/nginx"
)

func TestNginxFailureStageStaysInProtectedLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hostlier.log")
	op := &Operation{ID: "operation-1", Kind: "deploy", Name: "app"}
	c := &Controller{opts: Options{LogPath: path, Now: time.Now}, state: State{Operations: map[string]*Operation{op.ID: op}}}
	err := &nginx.ActivationError{Stage: "tls-cutover", Err: &nginx.ActivationError{Stage: "certificate-issuance", Err: errors.New("private certbot response")}}
	c.failOperation(op, err)
	if op.Error == nil || op.Error.Code != "RUNTIME_FAILED" || strings.Contains(op.Error.Message, "certificate") {
		t.Fatal("private activation detail leaked into operation response", op.Error)
	}
	for _, event := range c.state.Events {
		if strings.Contains(event.Message, "certificate") || strings.Contains(event.Message, "private") {
			t.Fatal("private activation detail leaked into public events", event)
		}
	}
	data, readErr := os.ReadFile(path)
	if readErr != nil || !strings.Contains(string(data), "tls-cutover/certificate-issuance") || strings.Contains(string(data), "private certbot response") {
		t.Fatal("protected diagnostic did not retain only the fixed stage", readErr, string(data))
	}
	info, statErr := os.Stat(path)
	if statErr != nil || info.Mode().Perm() != 0600 {
		t.Fatal("diagnostic log is not owner-only", statErr)
	}
	if stage := protectedFailureStage(model.Err("OTHER", "private")); stage != "" {
		t.Fatal("untrusted runtime error became an activation stage", stage)
	}
}

// failTestOperation records a single operation failure under the controller lock.
func failTestOperation(c *Controller, id string, err error) *model.Error {
	op := &Operation{ID: id, Kind: "deploy", Name: "app"}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.state.Operations[op.ID] = op
	c.failOperation(op, err)
	return op.Error
}

// TestFailOperationPreservesCuratedHostlierMessages keeps curated model.Error details while hiding raw runtime errors.
func TestFailOperationPreservesCuratedHostlierMessages(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, nil)
	// Close the temporary controller store before cleanup.
	t.Cleanup(func() { closeController(t, c) })
	routeErr := failTestOperation(c, "op-route", model.Err("ROUTE_OWNED", "Route https://app.example.com overlaps primary route owned by existing-app"))
	// Curated Hostlier errors must retain both code and actionable message.
	if routeErr == nil || routeErr.Code != "ROUTE_OWNED" || !strings.Contains(routeErr.Message, "existing-app") {
		t.Fatalf("expected curated ROUTE_OWNED message, got %+v", routeErr)
	}
	rawErr := failTestOperation(c, "op-raw", errors.New("raw stderr with internal details"))
	// Untyped runtime errors must still collapse to the generic sanitized message.
	if rawErr == nil || rawErr.Code != "RUNTIME_FAILED" || rawErr.Message != "Runtime operation failed; inspect server diagnostics" {
		t.Fatalf("raw error was not sanitized: %+v", rawErr)
	}
}

// TestFailOperationRedactsCuratedSecrets removes retained secret values and normalizes newlines in curated messages.
func TestFailOperationRedactsCuratedSecrets(t *testing.T) {
	c := newTestController(t, t.TempDir(), &recordingRuntime{}, nil)
	// Close the temporary controller store before cleanup.
	t.Cleanup(func() { closeController(t, c) })
	_, _ = call(t, c, true, "PUT", "/v1/secrets/db-pass", map[string]any{"value": "super-secret-value", "requestId": "s1"}, "")
	redactedErr := failTestOperation(c, "op-redact", model.Err("IMAGE_PULL", "pull failed with super-secret-value\nmultiline"))
	// Retained secrets must always be redacted and newlines normalized in persisted messages.
	if redactedErr == nil || redactedErr.Code != "IMAGE_PULL" || strings.Contains(redactedErr.Message, "super-secret-value") || strings.Contains(redactedErr.Message, "\n") {
		t.Fatalf("curated error was not redacted/normalized: %+v", redactedErr)
	}
}
