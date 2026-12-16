package engines

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"hostlier/pkg/workflow"
)

// capturePostgresOwnership pins the actual objects after scoped login and ownership verification.
func capturePostgresOwnership(ctx context.Context, app *pgx.Conn, p *payload) error {
	return app.QueryRow(ctx, `SELECT oid, datdba FROM pg_catalog.pg_database
		WHERE datname = current_database() AND datdba = current_user::regrole::oid`).Scan(&p.DatabaseOID, &p.RoleOID)
}

// purgePostgres requires the original approval, its encrypted success receipt and the same admin endpoint.
func purgePostgres(ctx context.Context, req workflow.Request, c Config, prepared payload) error {
	var owned payload
	// A plan alone proves no ownership. Old, unrelated or incomplete receipts cannot authorize a drop.
	if json.Unmarshal(req.Previous, &owned) != nil || owned.Fingerprint != prepared.Fingerprint ||
		owned.Credentials.Username != identity(req) || owned.Credentials.Password != prepared.Credentials.Password ||
		owned.Credentials.Database != c.Database || owned.DatabaseOID == 0 || owned.RoleOID == 0 {
		return errors.New("postgres purge requires matching ownership evidence")
	}
	u, err := connection("postgres", req)
	// Refuse destructive operations over a connection without verified server identity.
	if err != nil || u.Query().Get("sslmode") != "verify-full" {
		return errors.New("postgres purge requires verified TLS")
	}
	db, err := connectPostgres(ctx, u.String(), req)
	// Driver errors may contain privileged connection details.
	if err != nil {
		return errors.New("postgres purge connection failed")
	}
	defer db.Close(ctx)
	return dropOwnedPostgres(ctx, db, owned)
}

// dropOwnedPostgres supports a retry after either nontransactional drop without adopting same-name replacements.
func dropOwnedPostgres(ctx context.Context, db *pgx.Conn, owned payload) error {
	name, username := owned.Credentials.Database, owned.Credentials.Username
	var database, role, safe bool
	// Check both directions of identity, ownership, role scope and dependencies outside the tenant database.
	// Only the provisioning administrator may be granted the dedicated role.
	err := db.QueryRow(ctx, `
		SELECT EXISTS (SELECT FROM pg_catalog.pg_database WHERE datname=$1 OR oid=$3),
		       EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname=$2 OR oid=$4),
		       EXISTS (SELECT FROM pg_catalog.pg_roles r WHERE r.oid=$4 AND r.rolname=$2
		         AND r.rolcanlogin AND NOT (r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication OR r.rolbypassrls)
		         AND r.rolname <> current_user
		         AND NOT EXISTS (SELECT FROM pg_catalog.pg_auth_members WHERE member=r.oid OR
		           (roleid=r.oid AND member<>current_user::regrole::oid))
		         AND NOT EXISTS (SELECT FROM pg_catalog.pg_database d WHERE (d.datname=$1 OR d.oid=$3 OR d.datdba=r.oid)
		           AND (d.datname<>$1 OR d.oid<>$3 OR d.datdba<>r.oid OR d.datistemplate OR d.datname=current_database()))
		         AND NOT EXISTS (SELECT FROM pg_catalog.pg_shdepend WHERE refclassid='pg_catalog.pg_authid'::regclass AND refobjid=r.oid
		           AND dbid<>$3 AND NOT (classid='pg_catalog.pg_database'::regclass AND objid=$3)
		           AND classid<>'pg_catalog.pg_auth_members'::regclass))`,
		name, username, owned.DatabaseOID, owned.RoleOID).Scan(&database, &role, &safe)
	// An unavailable catalog cannot establish absence.
	if err != nil {
		return errors.New("postgres purge ownership check failed")
	}
	// A lost completion acknowledgement may leave neither object behind.
	if !database && !role {
		return nil
	}
	// Never remove a replacement, a shared role, or a database without its recorded owner.
	if !safe {
		return errors.New("postgres purge ownership changed")
	}
	quotedRole := pgx.Identifier{username}.Sanitize()
	// Drop only as the verified owner, without terminating unrelated sessions or cascading privileges.
	if database {
		// The provisioning admin may have SET permission without inherited owner privileges.
		if _, err := db.Exec(ctx, "SET ROLE "+quotedRole); err != nil {
			return errors.New("postgres purge cannot assume owner")
		}
		// An active session must block teardown and preserve the role for retry.
		if _, err := db.Exec(ctx, "DROP DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
			return errors.New("postgres database purge failed")
		}
		// Role removal requires the original administrator's privileges.
		if _, err := db.Exec(ctx, "RESET ROLE"); err != nil {
			return errors.New("postgres purge cannot restore administrator")
		}
	}
	// PostgreSQL also refuses DROP ROLE if new dependencies have appeared since inspection.
	if _, err := db.Exec(ctx, "DROP ROLE "+quotedRole); err != nil {
		return errors.New("postgres role purge failed")
	}
	return nil
}
