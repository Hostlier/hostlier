package appaccess

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeConfig(t *testing.T, body string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "app-access.yaml")
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	return path
}

const smtpEmail = `email:
  provider: smtp
  from: access@acme.dev
  smtp: {host: smtp.acme.dev, port: "465", mode: tls}
`

func TestLoadSettingsMissingFileFallsBack(t *testing.T) {
	settings, err := LoadSettings(filepath.Join(t.TempDir(), "absent.yaml"))
	if settings != nil || err != nil {
		t.Fatal(settings, err)
	}
}

func TestLoadSettingsAppliesDefaultsAndOverrides(t *testing.T) {
	settings, err := LoadSettings(writeConfig(t, smtpEmail, 0600))
	if err != nil || settings.Sender == nil {
		t.Fatal(settings, err)
	}
	if settings.SessionTTL != 168*time.Hour || settings.CodeTTL != CodeTTL || settings.CodeAttempts != MaxCodeAttempts || settings.LinkTTL != LinkTTL {
		t.Fatalf("defaults: %+v", settings)
	}
	body := smtpEmail + `defaults: {sessionTTL: 24h, codeTTL: 5m, codeAttempts: 3, inviteLinkTTL: 48h}
branding: {productName: Acme}
`
	settings, err = LoadSettings(writeConfig(t, body, 0600))
	if err != nil || settings.SessionTTL != 24*time.Hour || settings.CodeTTL != 5*time.Minute || settings.CodeAttempts != 3 || settings.LinkTTL != 48*time.Hour || settings.ProductName != "Acme" {
		t.Fatal(settings, err)
	}
}

func TestLoadSettingsRejectsUnsafeOrInvalidFiles(t *testing.T) {
	cases := map[string]struct {
		body string
		mode os.FileMode
		want string
	}{
		"shared permissions": {smtpEmail, 0644, "owner-only"},
		"unknown field":      {smtpEmail + "allowedEmails: [a@x.com]\n", 0600, "invalid"},
		"no provider":        {"defaults: {codeTTL: 5m}\n", 0600, "email.provider"},
		"code too long":      {smtpEmail + "defaults: {codeTTL: 2h}\n", 0600, "codeTTL"},
		"link too long":      {smtpEmail + "defaults: {inviteLinkTTL: 2000h}\n", 0600, "inviteLinkTTL"},
		"session too short":  {smtpEmail + "defaults: {sessionTTL: 1m}\n", 0600, "sessionTTL"},
		"attempts":           {smtpEmail + "defaults: {codeAttempts: 50}\n", 0600, "codeAttempts"},
		"branding markup":    {smtpEmail + "branding: {productName: \"<b>x</b>\"}\n", 0600, "productName"},
		"bad smtp":           {"email: {provider: smtp, from: a@x.com, smtp: {host: h, port: \"25\", mode: plain}}\n", 0600, "SMTP"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := LoadSettings(writeConfig(t, tc.body, tc.mode))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestConfiguredCodeTTLAndAttemptsApply(t *testing.T) {
	s, _, mail, now := fixture()
	s.Configure(Settings{SessionTTL: time.Hour, CodeTTL: 2 * time.Minute, CodeAttempts: 2, LinkTTL: time.Hour, ProductName: "Acme"})
	if s.Sender != mail {
		t.Fatal("Configure without a sender replaced the existing sender")
	}
	id, err := s.Begin(context.Background(), "web", "a@x.com", "web.example.test", "")
	if err != nil || mail.sent[0].ExpiresInSeconds != 120 || !strings.Contains(mail.sent[0].DeviceName, "Acme") {
		t.Fatal(err, mail.sent)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.Verify("web", id, "000000"); err == nil {
			t.Fatal("wrong code accepted")
		}
	}
	if _, err := s.Verify("web", id, mail.sent[0].Code); err == nil {
		t.Fatal("code accepted after the configured attempt limit")
	}
	s, _, mail, now = fixture()
	s.Configure(Settings{SessionTTL: time.Hour, CodeTTL: 2 * time.Minute, CodeAttempts: 2, LinkTTL: time.Hour})
	id, _ = s.Begin(context.Background(), "web", "a@x.com", "web.example.test", "")
	*now = now.Add(3 * time.Minute)
	if _, err := s.Verify("web", id, mail.sent[0].Code); err == nil {
		t.Fatal("code accepted after the configured lifetime")
	}
}

func TestFriendlyDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{time.Minute: "1 minute", 10 * time.Minute: "10 minutes", time.Hour: "1 hour", 90 * time.Minute: "90 minutes"} {
		if got := friendlyDuration(d); got != want {
			t.Errorf("%s: %q", d, got)
		}
	}
}
