package config

import (
	"reflect"
	"testing"
	"time"

	"hostlier/internal/model"
)

func accessProject(a *model.AccessPolicy) model.Project {
	return model.Project{Version: 1, Name: "web", Image: "nginx", Port: 80, Route: "web.example.test", Access: a}
}

func TestAccessNormalizesInvites(t *testing.T) {
	p, err := ValidateProject(accessProject(&model.AccessPolicy{Mode: "invite", Invites: []string{" B@X.com", "a@x.com", "b@x.com"}, SessionTTL: "24h"}))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.Access.Invites, []string{"a@x.com", "b@x.com"}) || !model.InviteOnly(p) {
		t.Fatalf("%+v", p.Access)
	}
	if AccessSessionTTL(p.Access) != 24*time.Hour || AccessSessionTTL(nil) != DefaultAccessSessionTTL {
		t.Fatal("session ttl")
	}
}

func TestAccessExplicitPublicMatchesAbsent(t *testing.T) {
	p, err := ValidateProject(accessProject(&model.AccessPolicy{Mode: "public"}))
	if err != nil || p.Access != nil {
		t.Fatalf("%v %+v", err, p.Access)
	}
}

func TestAccessRejectsInvalidSettings(t *testing.T) {
	for name, a := range map[string]*model.AccessPolicy{
		"mode":       {Mode: "password"},
		"empty-mode": {},
		"email":      {Mode: "invite", Invites: []string{"not-an-email"}},
		"ttl-short":  {Mode: "invite", SessionTTL: "1m"},
		"ttl-long":   {Mode: "invite", SessionTTL: "1000h"},
		"ttl-syntax": {Mode: "invite", SessionTTL: "week"},
		"public-ttl": {Mode: "public", SessionTTL: "1h"},
	} {
		if _, err := ValidateProject(accessProject(a)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	cron := accessProject(&model.AccessPolicy{Mode: "invite"})
	cron.Kind = model.CronKind
	if _, err := ValidateProject(cron); err == nil {
		t.Error("cron access accepted")
	}
}
