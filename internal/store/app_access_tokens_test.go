package store

import (
	"testing"
	"time"
)

func TestAppAccessTokensCascadeAndPermission(t *testing.T) {
	state := map[string]string{}
	s, err := Open(t.TempDir(), &state)
	if err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(1_700_000_000_000)
	settings := AppAccessSettings{SessionTTL: time.Hour, Routes: []AccessRoute{{Host: "api.example.test", Base: "/", Clients: []string{"token"}}}}
	if err := s.SetAppAccess("api", settings, []string{"a@x.com"}, now); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.AppAccess("api"); len(got.Routes) != 1 || got.Routes[0].Clients[0] != "token" {
		t.Fatalf("clients not retained: %+v", got)
	}
	if err := s.CreateAppAccessToken(AccessToken{ID: "tok_x", Hash: "h-x", App: "api", Email: "nobody@x.com", CreatedBy: "operator"}); err != ErrAccessTokenInvalid {
		t.Fatalf("token for uninvited address: %v", err)
	}
	if err := s.CreateAppAccessToken(AccessToken{ID: "tok_1", Hash: "h-1", App: "api", Email: "a@x.com", Name: "ci", CreatedAt: now.UnixMilli(), CreatedBy: "operator"}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.AppAccessTokenByHash("h-1"); err != nil || got.ID != "tok_1" || got.Hash != "h-1" {
		t.Fatal(got, err)
	}
	if ok, _ := s.AppAccessTokenPermission("api", "a@x.com"); ok {
		t.Fatal("permission defaults on")
	}
	if found, err := s.SetAppAccessTokenPermission("api", "a@x.com", true); !found || err != nil {
		t.Fatal(found, err)
	}
	invites, _ := s.AppAccessInvites("api")
	if len(invites) != 1 || !invites[0].Tokens {
		t.Fatalf("%+v", invites)
	}
	if err := s.CreateAppAccessToken(AccessToken{ID: "tok_2", Hash: "h-2", App: "api", Email: "a@x.com", CreatedBy: "self:a@x.com"}); err != nil {
		t.Fatal(err)
	}
	// Withdrawing the permission removes every token bound to the address, including non-expiring ones.
	if _, err := s.SetAppAccessTokenPermission("api", "a@x.com", false); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.AppAccessTokens("api", ""); len(list) != 0 {
		t.Fatalf("tokens survived permission withdrawal: %+v", list)
	}
	if err := s.CreateAppAccessToken(AccessToken{ID: "tok_3", Hash: "h-3", App: "api", Email: "a@x.com", CreatedBy: "operator"}); err != nil {
		t.Fatal(err)
	}
	if removed, _ := s.RevokeAppAccessToken("api", "b@x.com", "tok_3"); removed {
		t.Fatal("another invitee revoked a token")
	}
	if err := s.CreateAppAccessToken(AccessToken{ID: "tok_4", Hash: "h-4", App: "api", Email: "a@x.com", CreatedBy: "operator"}); err != nil {
		t.Fatal(err)
	}
	if removed, _ := s.RevokeAppAccessToken("api", "", "tok_4"); !removed {
		t.Fatal("individual revoke failed")
	}
	if _, err := s.RevokeAppAccess("api", "a@x.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppAccessTokenByHash("h-3"); err != ErrAccessTokenInvalid {
		t.Fatal("token survived invite revocation")
	}
	if err := s.InviteAppAccess("api", "a@x.com", now); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.AppAccessTokenPermission("api", "a@x.com"); ok {
		t.Fatal("re-invite restored token permission")
	}
}
