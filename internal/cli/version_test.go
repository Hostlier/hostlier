package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"hostlier/internal/buildinfo"
)

func TestCLIVersionCommandsAndFlags(t *testing.T) {
	origVersion, origCommit, origDate := buildinfo.Version, buildinfo.Commit, buildinfo.Date
	t.Cleanup(func() { buildinfo.Version, buildinfo.Commit, buildinfo.Date = origVersion, origCommit, origDate })
	buildinfo.Version = "v0.2.1"
	buildinfo.Commit = "4d38bf9d10a473be2fece467298bd6297ee7b2cc"
	buildinfo.Date = "2026-12-15T10:50:00Z"

	for _, args := range [][]string{{"version"}, {"--version"}, {"-v"}} {
		out, err := invoke(args, "", Options{})
		if err != nil {
			t.Fatalf("%v failed: %v", args, err)
		}
		if !strings.HasPrefix(strings.TrimSpace(out), "hostlier v0.2.1 (commit 4d38bf9d10a4, built 2026-12-15T10:50:00Z, ") {
			t.Fatalf("%v output = %q", args, out)
		}
	}

	for _, args := range [][]string{{"version", "--json"}, {"--version", "--json"}} {
		out, err := invoke(args, "", Options{})
		if err != nil {
			t.Fatalf("%v failed: %v", args, err)
		}
		var got buildinfo.Info
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("%v invalid JSON %q: %v", args, out, err)
		}
		if got.Version != "v0.2.1" || got.Commit != buildinfo.Commit || got.Date != buildinfo.Date {
			t.Fatalf("%v decoded = %+v", args, got)
		}
	}

	// Subcommand --version TAG must remain a value-taking flag.
	parsed, err := parse([]string{"package", "install", "postgres", "--version", "v1.2.3"})
	if err != nil {
		t.Fatalf("subcommand --version parsing broke: %v", err)
	}
	if parsed.flags["version"] != "v1.2.3" || parsed.flags["cli-version"] != "" {
		t.Fatalf("unexpected subcommand flags: %+v", parsed.flags)
	}
}
