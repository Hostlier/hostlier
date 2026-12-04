package controllercmd

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestAppAccessTestEmailValidatesBeforeSending(t *testing.T) {
	var out, errOut bytes.Buffer
	ctx := context.Background()
	if err := runAppAccess(ctx, nil, &out, &errOut); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatal(err)
	}
	if err := runAppAccess(ctx, []string{"test-email", "--to", "not-an-address"}, &out, &errOut); err == nil {
		t.Fatal("invalid recipient accepted")
	}
	missing := filepath.Join(t.TempDir(), "app-access.yaml")
	if err := runAppAccess(ctx, []string{"test-email", "--to", "a@x.com", "--config", missing}, &out, &errOut); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatal(err)
	}
}
