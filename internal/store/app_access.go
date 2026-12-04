package store

import (
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// AccessRoute is one host and path prefix whose edge consults the controller for an invite-only app.
type AccessRoute struct {
	Host string `json:"host"`
	Base string `json:"base"`
	// Clients lists accepted credentials; empty means browser only, as recorded before tokens existed.
	Clients []string `json:"clients,omitempty"`
}

// AppAccessSettings is the controller's retained view of an invite-only application.
type AppAccessSettings struct {
	SessionTTL time.Duration
	Routes     []AccessRoute
}

// AccessInvite is one invited address.
type AccessInvite struct {
	Email     string `json:"email"`
	CreatedAt int64  `json:"createdAt"`
	Tokens    bool   `json:"tokens"`
}

// ErrAccessLinkInvalid reports a missing, expired, used or revoked invite link.
var ErrAccessLinkInvalid = errors.New("invite link is invalid or expired")

// initializeAppAccess keeps invites outside the snapshot so CLI changes and revocations apply without a redeploy.
func (s *Store) initializeAppAccess() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS app_access_settings (app TEXT PRIMARY KEY, session_ttl INTEGER NOT NULL, routes TEXT NOT NULL);
	 CREATE TABLE IF NOT EXISTS app_access_invites (app TEXT NOT NULL, email TEXT NOT NULL, created_at INTEGER NOT NULL, PRIMARY KEY(app,email));
	 CREATE TABLE IF NOT EXISTS app_access_revocations (app TEXT NOT NULL, email TEXT NOT NULL, PRIMARY KEY(app,email));
	 CREATE TABLE IF NOT EXISTS app_access_links (hash TEXT PRIMARY KEY, app TEXT NOT NULL, email TEXT NOT NULL, expires_at INTEGER NOT NULL);
	 CREATE TABLE IF NOT EXISTS app_access_tokens (id TEXT PRIMARY KEY, hash TEXT NOT NULL UNIQUE, app TEXT NOT NULL, email TEXT NOT NULL, name TEXT NOT NULL, expires_at INTEGER NOT NULL, created_at INTEGER NOT NULL, last_used_at INTEGER NOT NULL DEFAULT 0, created_by TEXT NOT NULL);
	 CREATE INDEX IF NOT EXISTS app_access_tokens_owner ON app_access_tokens(app, email);`)
	if err != nil {
		return err
	}
	return s.addAppAccessInviteTokensColumn()
}

// addAppAccessInviteTokensColumn upgrades invite tables created before per-invitee token permission existed.
func (s *Store) addAppAccessInviteTokensColumn() error {
	rows, err := s.db.Query("PRAGMA table_info(app_access_invites)")
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var cid, notNull, pk int
		var name, kind string
		var def sql.NullString
		if err := rows.Scan(&cid, &name, &kind, &notNull, &def, &pk); err != nil {
			rows.Close()
			return err
		}
		found = found || name == "tokens"
	}
	rows.Close()
	if err := rows.Err(); err != nil || found {
		return err
	}
	_, err = s.db.Exec("ALTER TABLE app_access_invites ADD COLUMN tokens INTEGER NOT NULL DEFAULT 0")
	return err
}

// DeriveKey returns a purpose-bound key that survives restarts because it derives from the state key.
func (s *Store) DeriveKey(label string) []byte {
	mac := hmac.New(sha256.New, s.macKey)
	mac.Write([]byte("hostlier-derived-key-v1\x00"))
	mac.Write([]byte(label))
	return mac.Sum(nil)
}

// SetAppAccess records an invite-only deployment and merges its YAML seed list.
// Addresses revoked through the CLI stay revoked even when the YAML still lists them,
// otherwise every redeploy would silently undo a revocation.
func (s *Store) SetAppAccess(app string, settings AppAccessSettings, seed []string, now time.Time) error {
	routes, err := json.Marshal(settings.Routes)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("INSERT INTO app_access_settings(app,session_ttl,routes) VALUES(?,?,?) ON CONFLICT(app) DO UPDATE SET session_ttl=excluded.session_ttl, routes=excluded.routes", app, int64(settings.SessionTTL), string(routes)); err != nil {
		return err
	}
	for _, email := range seed {
		if _, err = tx.Exec("INSERT OR IGNORE INTO app_access_invites(app,email,created_at) SELECT ?,?,? WHERE NOT EXISTS (SELECT 1 FROM app_access_revocations WHERE app=? AND email=?)", app, email, now.UnixMilli(), app, email); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// AppAccess returns the retained settings; ok is false for apps never deployed invite-only.
func (s *Store) AppAccess(app string) (AppAccessSettings, bool, error) {
	var settings AppAccessSettings
	var ttl int64
	var routes string
	err := s.db.QueryRow("SELECT session_ttl, routes FROM app_access_settings WHERE app=?", app).Scan(&ttl, &routes)
	if errors.Is(err, sql.ErrNoRows) {
		return settings, false, nil
	}
	if err != nil {
		return settings, false, err
	}
	settings.SessionTTL = time.Duration(ttl)
	return settings, true, json.Unmarshal([]byte(routes), &settings.Routes)
}

// InviteAppAccess adds an address and lifts any earlier revocation.
func (s *Store) InviteAppAccess(app, email string, now time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("DELETE FROM app_access_revocations WHERE app=? AND email=?", app, email); err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT OR IGNORE INTO app_access_invites(app,email,created_at) VALUES(?,?,?)", app, email, now.UnixMilli()); err != nil {
		return err
	}
	return tx.Commit()
}

// RevokeAppAccess removes an address, its outstanding links and blocks re-seeding from YAML.
func (s *Store) RevokeAppAccess(app, email string) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.Exec("DELETE FROM app_access_invites WHERE app=? AND email=?", app, email)
	if err != nil {
		return false, err
	}
	removed, _ := result.RowsAffected()
	if _, err = tx.Exec("DELETE FROM app_access_links WHERE app=? AND email=?", app, email); err != nil {
		return false, err
	}
	if _, err = tx.Exec("DELETE FROM app_access_tokens WHERE app=? AND email=?", app, email); err != nil {
		return false, err
	}
	if _, err = tx.Exec("INSERT OR IGNORE INTO app_access_revocations(app,email) VALUES(?,?)", app, email); err != nil {
		return false, err
	}
	return removed > 0, tx.Commit()
}

// AppAccessInvited reports whether an address is currently invited.
func (s *Store) AppAccessInvited(app, email string) (bool, error) {
	var one int
	err := s.db.QueryRow("SELECT 1 FROM app_access_invites WHERE app=? AND email=?", app, email).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// AppAccessInvites lists invited addresses in a stable order.
func (s *Store) AppAccessInvites(app string) ([]AccessInvite, error) {
	rows, err := s.db.Query("SELECT email, created_at, tokens FROM app_access_invites WHERE app=? ORDER BY email", app)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AccessInvite{}
	for rows.Next() {
		var invite AccessInvite
		if err := rows.Scan(&invite.Email, &invite.CreatedAt, &invite.Tokens); err != nil {
			return nil, err
		}
		out = append(out, invite)
	}
	return out, rows.Err()
}

// CreateAppAccessLink stores only the hash of an invite link token.
func (s *Store) CreateAppAccessLink(hash, app, email string, expires time.Time) error {
	_, err := s.db.Exec("INSERT INTO app_access_links(hash,app,email,expires_at) VALUES(?,?,?,?)", hash, app, email, expires.UnixMilli())
	return err
}

// AppAccessLink resolves an unexpired link without consuming it.
func (s *Store) AppAccessLink(hash string, now time.Time) (app, email string, err error) {
	var expires int64
	err = s.db.QueryRow("SELECT app, email, expires_at FROM app_access_links WHERE hash=?", hash).Scan(&app, &email, &expires)
	if err != nil || now.UnixMilli() >= expires {
		return "", "", ErrAccessLinkInvalid
	}
	return app, email, nil
}

// ConsumeAppAccessLink deletes a link exactly once; a concurrent second redemption fails.
func (s *Store) ConsumeAppAccessLink(hash string, now time.Time) (app, email string, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback()
	var expires int64
	if err = tx.QueryRow("SELECT app, email, expires_at FROM app_access_links WHERE hash=?", hash).Scan(&app, &email, &expires); err != nil {
		return "", "", ErrAccessLinkInvalid
	}
	if _, err = tx.Exec("DELETE FROM app_access_links WHERE hash=?", hash); err != nil {
		return "", "", err
	}
	if err = tx.Commit(); err != nil {
		return "", "", err
	}
	if now.UnixMilli() >= expires {
		return "", "", ErrAccessLinkInvalid
	}
	return app, email, nil
}
