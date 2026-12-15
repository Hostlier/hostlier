package controllercmd

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"hostlier/internal/buildinfo"
)

func TestControllerVersionCommandsAndFlags(t *testing.T) {
	origVersion, origCommit, origDate := buildinfo.Version, buildinfo.Commit, buildinfo.Date
	t.Cleanup(func() { buildinfo.Version, buildinfo.Commit, buildinfo.Date = origVersion, origCommit, origDate })
	buildinfo.Version = "v0.2.1"
	buildinfo.Commit = "4d38bf9d10a473be2fece467298bd6297ee7b2cc"
	buildinfo.Date = "2026-12-15T10:50:00Z"

	for _, args := range [][]string{{"version"}, {"--version"}, {"-v"}} {
		var out, errOut bytes.Buffer
		if err := Run(context.Background(), args, strings.NewReader(""), &out, &errOut); err != nil {
			t.Fatalf("%v failed: %v", args, err)
		}
		if !strings.HasPrefix(strings.TrimSpace(out.String()), "hostlier-controller v0.2.1 (commit 4d38bf9d10a4, built 2026-12-15T10:50:00Z, ") {
			t.Fatalf("%v output = %q", args, out.String())
		}
	}

	var jsonOut, errOut bytes.Buffer
	if err := Run(context.Background(), []string{"version", "--json"}, strings.NewReader(""), &jsonOut, &errOut); err != nil {
		t.Fatalf("version --json failed: %v", err)
	}
	var got buildinfo.Info
	if err := json.Unmarshal(jsonOut.Bytes(), &got); err != nil {
		t.Fatalf("invalid JSON %q: %v", jsonOut.String(), err)
	}
	if got.Version != "v0.2.1" || got.Commit != buildinfo.Commit || got.Date != buildinfo.Date {
		t.Fatalf("unexpected JSON buildinfo: %+v", got)
	}

	if err := Run(context.Background(), []string{"version", "--bogus"}, strings.NewReader(""), &jsonOut, &errOut); err == nil {
		t.Fatal("expected unknown flag on version to fail")
	}
}
