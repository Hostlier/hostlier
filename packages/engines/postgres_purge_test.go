package engines

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"hostlier/pkg/workflow"
)

// postgresPurgeRequest models a retained database using only protected controller inputs.
func postgresPurgeRequest() workflow.Request {
	req := remoteRequest("postgres")
	req.Step.Package = "postgres"
	req.Step.Secrets = map[string]string{"connection": "pg-admin"}
	req.Step.Config["dropOnPurge"] = true
	return req
}

// TestPostgresPurgePolicy rejects borrowed databases, unsupported workflows and unproven ownership before connecting.
func TestPostgresPurgePolicy(t *testing.T) {
	pkg := Package{Engine: "postgres"}
	req := postgresPurgeRequest()
	plan, err := pkg.Handle(t.Context(), req)
	// An irreversible purge policy must be visible during review.
	if err != nil || !strings.Contains(plan.Prepared.Summary[0], "permanent app purge") {
		t.Fatal("missing purge review", err)
	}
	req.Action, req.Prepared, req.Previous = "purge", plan.Prepared.Payload, plan.Prepared.Payload
	// An unexecuted plan lacks the captured ownership IDs.
	if _, err := pkg.Handle(t.Context(), req); err == nil {
		t.Fatal("accepted a plan as ownership evidence")
	}
	delete(req.Step.Config, "dropOnPurge")
	// Default retention must apply even to a direct protocol invocation.
	if _, err := pkg.Handle(t.Context(), req); err == nil {
		t.Fatal("unapproved purge")
	}
	// Explicitly reject modes that cannot establish per-database ownership.
	for _, mode := range []string{"existing", "new-instance"} {
		req = postgresPurgeRequest()
		req.Step.Config["mode"] = mode
		// A malformed opt-in should fail during planning.
		if _, err := pkg.Handle(t.Context(), req); err == nil {
			t.Fatal("accepted dropOnPurge for", mode)
		}
	}
}

// TestPostgresPurgeLocal exercises the real private protocol on an explicitly supplied disposable TLS cluster.
func TestPostgresPurgeLocal(t *testing.T) {
	uri := os.Getenv("HOSTLIER_TEST_PURGE_POSTGRES_URL")
	// No ambient provider or application URL may opt into destructive tests.
	if uri == "" {
		t.Skip("requires a disposable loopback PostgreSQL cluster")
	}
	// Exercise both uninterrupted cleanup and recovery after the database has already been removed.
	testPostgresPurge(t, uri, false)
	testPostgresPurge(t, uri, true)
}

// testPostgresPurge provisions isolated objects and verifies cleanup after a chosen interruption point.
func testPostgresPurge(t *testing.T, uri string, interrupted bool) {
	t.Helper()
	req := postgresPurgeRequest()
	req.Secrets["connection"] = uri
	req.Secrets["caCertificatePEM"] = os.Getenv("HOSTLIER_TEST_PURGE_CA")
	req.Step.Secrets["caCertificatePEM"] = "pg-ca"
	req.Key = fmt.Sprintf("fixture/%d/database", time.Now().UnixNano())
	name := "test_" + identity(req)
	req.Step.Config["database"] = name
	u, err := connection("postgres", req)
	// Require an isolated local target before allowing the test to create any objects.
	if err != nil || u.Hostname() != "127.0.0.1" {
		t.Fatal("expected a loopback database")
	}
	ctx := t.Context()
	db, err := connectPostgres(ctx, uri, req)
	// The fixture needs independent administrative observation.
	if err != nil {
		t.Fatal("local admin connection failed")
	}
	defer db.Close(ctx)
	pkg := Package{Engine: "postgres"}
	plan, err := pkg.Handle(ctx, req)
	// Use exactly the reviewed credential payload for both apply and purge.
	if err != nil {
		t.Fatal(err)
	}
	req.Action, req.Prepared = "apply", plan.Prepared.Payload
	created, err := pkg.Handle(ctx, req)
	// Only a successful provisioning receipt may enter cleanup.
	if err != nil {
		t.Fatal(err)
	}
	req.Action, req.Previous = "purge", created.Result.State
	role := pgx.Identifier{identity(req)}.Sanitize()
	// A second database owner relationship makes the role shared.
	if _, err = db.Exec(ctx, "CREATE DATABASE "+name+"_other OWNER "+role); err != nil {
		t.Fatal(err)
	}
	// Sharing must stop cleanup before even the primary database is dropped.
	if _, err = pkg.Handle(ctx, req); err == nil {
		t.Fatal("accepted shared role")
	}
	// The test admin may have SET permission without inherited owner privileges.
	if _, err := db.Exec(ctx, "SET ROLE "+role); err != nil {
		t.Fatal(err)
	}
	// Remove only the test-created secondary database.
	if _, err = db.Exec(ctx, "DROP DATABASE "+name+"_other"); err != nil {
		t.Fatal(err)
	}
	// Restore the original authority for catalog inspection.
	if _, err := db.Exec(ctx, "RESET ROLE"); err != nil {
		t.Fatal(err)
	}
	var evidence payload
	// Simulate a replacement with an unchanged name and a different database OID.
	if json.Unmarshal(req.Previous, &evidence) != nil || evidence.DatabaseOID == 0 {
		t.Fatal("missing ownership evidence")
	}
	evidence.DatabaseOID++
	// The original database must survive a stale or mismatched receipt.
	if dropOwnedPostgres(ctx, db, evidence) == nil {
		t.Fatal("accepted mismatched database identity")
	}
	// Simulate losing the package process after DROP DATABASE but before DROP ROLE.
	if interrupted {
		// Act as the scoped owner, matching a provider admin without inherited ownership privileges.
		if _, err := db.Exec(ctx, "SET ROLE "+role); err != nil {
			t.Fatal(err)
		}
		// Removing only the database must leave the original role eligible for a retry.
		if _, err := db.Exec(ctx, "DROP DATABASE "+name); err != nil {
			t.Fatal(err)
		}
	}
	// A real drop followed by a repeated request must converge on the same absence.
	for attempt := 0; attempt < 2; attempt++ {
		body, _ := json.Marshal(req)
		var out bytes.Buffer
		// Go through the same executable protocol used by the controller.
		if err := Serve(ctx, "postgres", bytes.NewReader(body), &out); err != nil {
			t.Fatal(err)
		}
		var response workflow.Response
		// A purge result must explicitly acknowledge cleanup.
		if json.Unmarshal(out.Bytes(), &response) != nil || !response.Purged {
			t.Fatal("missing purge receipt")
		}
	}
	var remains bool
	// Confirm the actual provider state independently of the package response.
	if err := db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM pg_database WHERE datname=$1) OR EXISTS(SELECT FROM pg_roles WHERE rolname=$2)", name, identity(req)).Scan(&remains); err != nil || remains {
		t.Fatal("tenant resources remain", err)
	}
}
