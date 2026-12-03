package controllercmd

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"hostlier/internal/migration"
)

// TestMigrationCLIReviewAndApproval keeps this migration step within its validated recovery boundary.
func TestMigrationCLIReviewAndApproval(t *testing.T) {
	for _, tc := range []struct {
		name                                 string
		args                                 []string
		block, approve, wantApply, wantError bool
	}{
		{"preview", []string{"plan"}, false, false, false, false},
		{"declined", []string{"apply"}, false, false, false, true},
		{"approved", []string{"apply"}, false, true, true, false},
		{"explicit", []string{"apply", "--yes"}, false, false, true, false},
		{"blocked", []string{"apply", "--yes"}, true, true, false, true},
		{"dry", []string{"apply", "--dry-run", "--yes"}, false, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, diagnostics bytes.Buffer
			applied := false
			args := append(tc.args, "--backup-dir", "/tmp/migration-backup")
			deps := migrationDependencies{inspect: func(context.Context, migration.Options) (migration.Plan, error) {
				p := migration.Plan{Fingerprint: "reviewed", Changes: []string{"maintenance window"}}
				if tc.block {
					p.Errors = []string{"conflict"}
				}
				return p, nil
			}, confirm: func() (bool, error) {
				if !strings.Contains(out.String(), "reviewed") {
					t.Fatal("approval before preview")
				}
				return tc.approve, nil
			}, apply: func(_ context.Context, p migration.Plan, approved bool, _ func(string)) error {
				applied = approved
				return nil
			}}
			err := runMigration(t.Context(), args, strings.NewReader(""), &out, &diagnostics, deps)
			if (err != nil) != tc.wantError || applied != tc.wantApply {
				t.Fatal(err, applied, out.String())
			}
		})
	}
}

// TestMigrationRollbackDryRunAndStatusNeverMutate keeps this migration step within its validated recovery boundary.
func TestMigrationRollbackDryRunAndStatusNeverMutate(t *testing.T) {
	for _, args := range [][]string{{"status"}, {"rollback", "--dry-run", "--yes"}} {
		called := false
		deps := migrationDependencies{read: func(string) (*migration.Journal, error) { return &migration.Journal{Phase: "completed"}, nil }, rollback: func(context.Context, string, bool, func(string)) error { called = true; return nil }}
		var out bytes.Buffer
		if err := runMigration(t.Context(), args, strings.NewReader(""), &out, &out, deps); err != nil {
			t.Fatal(err)
		}
		if called {
			t.Fatal("read-only migration command mutated")
		}
	}
}
