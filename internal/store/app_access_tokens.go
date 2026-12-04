package store

import (
	"database/sql"
	"errors"
	"time"
)

// AccessToken is a stored machine credential for one invite-only app. Only the hash of the secret is kept.
type AccessToken struct {
	ID         string `json:"id"`
	Hash       string `json:"-"`
	App        string `json:"app"`
	Email      string `json:"email"`
	Name       string `json:"name"`
	ExpiresAt  int64  `json:"expiresAt"`
	CreatedAt  int64  `json:"createdAt"`
	LastUsedAt int64  `json:"lastUsedAt,omitempty"`
	CreatedBy  string `json:"createdBy"`
}

// ErrAccessTokenInvalid reports a missing token or one whose invitee is no longer invited.
var ErrAccessTokenInvalid = errors.New("access token is invalid")

// SetAppAccessTokenPermission grants or withdraws an invitee's right to mint personal tokens.
// Withdrawing it deletes every token bound to that address, so no credential outlives the permission.
func (s *Store) SetAppAccessTokenPermission(app, email string, allowed bool) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.Exec("UPDATE app_access_invites SET tokens=? WHERE app=? AND email=?", allowed, app, email)
	if err != nil {
		return false, err
	}
	changed, _ := result.RowsAffected()
	if changed == 0 {
		return false, nil
	}
	if !allowed {
		if _, err = tx.Exec("DELETE FROM app_access_tokens WHERE app=? AND email=?", app, email); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

// AppAccessTokenPermission reports whether a currently invited address may mint its own tokens.
func (s *Store) AppAccessTokenPermission(app, email string) (bool, error) {
	var allowed bool
	err := s.db.QueryRow("SELECT tokens FROM app_access_invites WHERE app=? AND email=?", app, email).Scan(&allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return allowed, err
}

// CreateAppAccessToken stores a token only while its address is invited, so a revoke racing an issue cannot leave a live token.
func (s *Store) CreateAppAccessToken(token AccessToken) error {
	result, err := s.db.Exec(`INSERT INTO app_access_tokens(id,hash,app,email,name,expires_at,created_at,created_by)
	 SELECT ?,?,?,?,?,?,?,? WHERE EXISTS (SELECT 1 FROM app_access_invites WHERE app=? AND email=?)`,
		token.ID, token.Hash, token.App, token.Email, token.Name, token.ExpiresAt, token.CreatedAt, token.CreatedBy, token.App, token.Email)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrAccessTokenInvalid
	}
	return nil
}

// AppAccessTokenByHash returns a token whose invitee is still invited; expiry is the caller's decision.
func (s *Store) AppAccessTokenByHash(hash string) (AccessToken, error) {
	var t AccessToken
	err := s.db.QueryRow(`SELECT t.id,t.hash,t.app,t.email,t.name,t.expires_at,t.created_at,t.last_used_at,t.created_by FROM app_access_tokens t
	 JOIN app_access_invites i ON i.app=t.app AND i.email=t.email WHERE t.hash=?`, hash).
		Scan(&t.ID, &t.Hash, &t.App, &t.Email, &t.Name, &t.ExpiresAt, &t.CreatedAt, &t.LastUsedAt, &t.CreatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrAccessTokenInvalid
	}
	return t, err
}

// TouchAppAccessToken records use; callers throttle it so the check path does not write on every request.
func (s *Store) TouchAppAccessToken(id string, now time.Time) error {
	_, err := s.db.Exec("UPDATE app_access_tokens SET last_used_at=? WHERE id=?", now.UnixMilli(), id)
	return err
}

// AppAccessTokens lists an app's tokens, optionally only those bound to one address.
func (s *Store) AppAccessTokens(app, email string) ([]AccessToken, error) {
	query := "SELECT id,app,email,name,expires_at,created_at,last_used_at,created_by FROM app_access_tokens WHERE app=?"
	args := []any{app}
	if email != "" {
		query += " AND email=?"
		args = append(args, email)
	}
	rows, err := s.db.Query(query+" ORDER BY created_at, id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AccessToken{}
	for rows.Next() {
		var t AccessToken
		if err := rows.Scan(&t.ID, &t.App, &t.Email, &t.Name, &t.ExpiresAt, &t.CreatedAt, &t.LastUsedAt, &t.CreatedBy); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokeAppAccessToken deletes one token; a non-empty email limits it to that invitee's own tokens.
func (s *Store) RevokeAppAccessToken(app, email, id string) (bool, error) {
	query, args := "DELETE FROM app_access_tokens WHERE app=? AND id=?", []any{app, id}
	if email != "" {
		query += " AND email=?"
		args = append(args, email)
	}
	result, err := s.db.Exec(query, args...)
	if err != nil {
		return false, err
	}
	n, _ := result.RowsAffected()
	return n > 0, nil
}

// AppAccessApps lists apps that have been deployed invite-only, for operator dashboards.
func (s *Store) AppAccessApps() ([]string, error) {
	rows, err := s.db.Query("SELECT app FROM app_access_settings ORDER BY app")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var app string
		if err := rows.Scan(&app); err != nil {
			return nil, err
		}
		out = append(out, app)
	}
	return out, rows.Err()
}
