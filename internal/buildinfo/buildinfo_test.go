package buildinfo

import (
	"strings"
	"testing"
)

func TestCurrentAndString(t *testing.T) {
	origVersion, origCommit, origDate := Version, Commit, Date
	t.Cleanup(func() { Version, Commit, Date = origVersion, origCommit, origDate })

	Version = "v0.2.1"
	Commit = "4d38bf9d10a473be2fece467298bd6297ee7b2cc"
	Date = "2026-12-15T10:50:00Z"

	info := Current()
	if info.Version != "v0.2.1" || info.Commit != Commit || info.Date != Date {
		t.Fatalf("unexpected buildinfo: %+v", info)
	}
	line := info.String("hostlier")
	if !strings.HasPrefix(line, "hostlier v0.2.1 (commit 4d38bf9d10a4, built 2026-12-15T10:50:00Z, ") {
		t.Fatalf("unexpected formatted banner: %q", line)
	}

	Version, Commit, Date = "", "", ""
	fallback := Current()
	if fallback.Version == "" || fallback.GoVersion == "" || fallback.OS == "" || fallback.Arch == "" {
		t.Fatalf("fallback missing fields: %+v", fallback)
	}
}
