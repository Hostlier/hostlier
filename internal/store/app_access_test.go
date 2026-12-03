package store

import (
	"bytes"
	"testing"
	"time"
)

func TestAppAccessInvitesRevocationsAndLinks(t *testing.T) {
	dir := t.TempDir()
	state := map[string]string{}
	s, err := Open(dir, &state)
	if err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(1_700_000_000_000)
	settings := AppAccessSettings{SessionTTL: time.Hour, Routes: []AccessRoute{{Host: "web.example.test", Base: "/"}}}
	if err := s.SetAppAccess("web", settings, []string{"a@x.com", "b@x.com"}, now); err != nil {
		t.Fatal(err)
	}
	if removed, err := s.RevokeAppAccess("web", "b@x.com"); err != nil || !removed {
		t.Fatal(removed, err)
	}
	// A redeploy with the same YAML must not undo the CLI revocation.
	if err := s.SetAppAccess("web", settings, []string{"a@x.com", "b@x.com"}, now); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.AppAccessInvited("web", "b@x.com"); ok {
		t.Fatal("revoked address reseeded")
	}
	if ok, _ := s.AppAccessInvited("other", "a@x.com"); ok {
		t.Fatal("invite leaked across apps")
	}
	if err := s.InviteAppAccess("web", "b@x.com", now); err != nil {
		t.Fatal(err)
	}
	invites, _ := s.AppAccessInvites("web")
	if len(invites) != 2 {
		t.Fatal(invites)
	}
	got, ok, err := s.AppAccess("web")
	if err != nil || !ok || got.SessionTTL != time.Hour || got.Routes[0].Host != "web.example.test" {
		t.Fatal(got, ok, err)
	}

	if err := s.CreateAppAccessLink("h1", "web", "a@x.com", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AppAccessLink("h1", now.Add(2*time.Hour)); err == nil {
		t.Fatal("expired link resolved")
	}
	if app, email, err := s.ConsumeAppAccessLink("h1", now); err != nil || app != "web" || email != "a@x.com" {
		t.Fatal(app, email, err)
	}
	if _, _, err := s.ConsumeAppAccessLink("h1", now); err == nil {
		t.Fatal("link reused")
	}
	s.CreateAppAccessLink("h2", "web", "a@x.com", now.Add(time.Hour))
	s.RevokeAppAccess("web", "a@x.com")
	if _, _, err := s.AppAccessLink("h2", now); err == nil {
		t.Fatal("revocation kept link")
	}

	key := s.DeriveKey("x")
	s.Close()
	reopened, err := Open(dir, &state)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if !bytes.Equal(key, reopened.DeriveKey("x")) || bytes.Equal(key, reopened.DeriveKey("y")) {
		t.Fatal("derived key not stable and purpose-bound")
	}
}
