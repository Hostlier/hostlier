package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"hostlier/internal/model"
)

func privateServer(policy model.PrivateDomain) model.ServerConfig {
	return model.ServerConfig{Version: 1, Domains: []string{"example.com", "corp.internal"}, Private: map[string]model.PrivateDomain{"corp.internal": policy}}
}

func TestPublicOnlyServerConfigIsUnchanged(t *testing.T) {
	s, err := ValidateServer(model.ServerConfig{Version: 1, Domains: []string{"example.com"}})
	if err != nil || s.Private != nil {
		t.Fatalf("public-only configuration changed: %+v %v", s, err)
	}
}

func TestPrivateDomainModesValidateAndNormalize(t *testing.T) {
	cases := map[string]model.DomainTLS{
		"files":    {Mode: "files", Certificate: "/etc/hostlier/tls/fullchain.pem", Key: "/etc/hostlier/tls/privkey.pem"},
		"internal": {Mode: "internal"},
		"ca":       {Mode: "ca", Certificate: "/etc/hostlier/tls/inter.pem", Key: "/etc/hostlier/tls/inter.key", CA: "/etc/hostlier/tls/root.pem"},
		"acme":     {Mode: "acme", Directory: "https://vault.corp:8200/v1/pki/acme/directory", CA: "/etc/hostlier/tls/root.pem", EAB: &model.DomainEAB{KeyID: "kid", MACKeyFile: "/etc/hostlier/tls/eab"}},
	}
	for name, tls := range cases {
		s, err := ValidateServer(privateServer(model.PrivateDomain{Allow: []string{"10.1.2.3/8", "100.64.0.1", "fd00::/8", "10.0.0.0/8"}, TLS: tls}))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := s.Private["corp.internal"].Allow
		if !reflect.DeepEqual(got, []string{"10.0.0.0/8", "100.64.0.1/32", "fd00::/8"}) {
			t.Fatalf("%s: allow = %v", name, got)
		}
	}
}

func TestPrivateDomainRejections(t *testing.T) {
	allow := []string{"10.0.0.0/8"}
	files := model.DomainTLS{Mode: "files", Certificate: "/c.pem", Key: "/k.pem"}
	cases := map[string]struct {
		config model.ServerConfig
		want   string
	}{
		"not listed":        {model.ServerConfig{Version: 1, Domains: []string{"example.com"}, Private: map[string]model.PrivateDomain{"corp.internal": {Allow: allow, TLS: files}}}, "must also be listed"},
		"empty allow":       {privateServer(model.PrivateDomain{TLS: files}), "allow must list"},
		"allow all v4":      {privateServer(model.PrivateDomain{Allow: []string{"0.0.0.0/0"}, TLS: files}), "allows every address"},
		"allow all v6":      {privateServer(model.PrivateDomain{Allow: []string{"::/0"}, TLS: files}), "allows every address"},
		"allow hostname":    {privateServer(model.PrivateDomain{Allow: []string{"vpn.corp"}, TLS: files}), "invalid network"},
		"no mode":           {privateServer(model.PrivateDomain{Allow: allow}), "mode is required"},
		"bad mode":          {privateServer(model.PrivateDomain{Allow: allow, TLS: model.DomainTLS{Mode: "letsencrypt"}}), "mode must be"},
		"files no key":      {privateServer(model.PrivateDomain{Allow: allow, TLS: model.DomainTLS{Mode: "files", Certificate: "/c.pem"}}), "key is required"},
		"internal + cert":   {privateServer(model.PrivateDomain{Allow: allow, TLS: model.DomainTLS{Mode: "internal", Certificate: "/c.pem"}}), "certificate is not used"},
		"ca no root":        {privateServer(model.PrivateDomain{Allow: allow, TLS: model.DomainTLS{Mode: "ca", Certificate: "/c.pem", Key: "/k.pem"}}), "ca is required"},
		"acme no dir":       {privateServer(model.PrivateDomain{Allow: allow, TLS: model.DomainTLS{Mode: "acme"}}), "directory is required"},
		"acme http":         {privateServer(model.PrivateDomain{Allow: allow, TLS: model.DomainTLS{Mode: "acme", Directory: "http://vault.corp/acme"}}), "https URL"},
		"acme creds":        {privateServer(model.PrivateDomain{Allow: allow, TLS: model.DomainTLS{Mode: "acme", Directory: "https://u:p@vault.corp/acme"}}), "https URL"},
		"acme brace":        {privateServer(model.PrivateDomain{Allow: allow, TLS: model.DomainTLS{Mode: "acme", Directory: "https://vault.corp/{env.X}"}}), "braces"},
		"eab brace":         {privateServer(model.PrivateDomain{Allow: allow, TLS: model.DomainTLS{Mode: "acme", Directory: "https://vault.corp/acme", EAB: &model.DomainEAB{KeyID: "{file./etc/shadow}", MACKeyFile: "/m"}}}), "keyId"},
		"relative path":     {privateServer(model.PrivateDomain{Allow: allow, TLS: model.DomainTLS{Mode: "files", Certificate: "tls/c.pem", Key: "/k.pem"}}), "clean absolute path"},
		"placeholder":       {privateServer(model.PrivateDomain{Allow: allow, TLS: model.DomainTLS{Mode: "files", Certificate: "/{env.HOME}/c.pem", Key: "/k.pem"}}), "braces"},
		"public in private": {model.ServerConfig{Version: 1, Domains: []string{"corp.internal", "apps.corp.internal"}, Private: map[string]model.PrivateDomain{"corp.internal": {Allow: allow, TLS: files}}}, "inside private domain"},
	}
	for name, tc := range cases {
		_, err := ValidateServer(tc.config)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", name, err, tc.want)
		}
	}
}

func TestPrivateDomainNestedInPublicDomainIsAllowed(t *testing.T) {
	_, err := ValidateServer(model.ServerConfig{Version: 1, Domains: []string{"example.com", "internal.example.com"}, Private: map[string]model.PrivateDomain{"internal.example.com": {Allow: []string{"10.0.0.0/8"}, TLS: model.DomainTLS{Mode: "internal"}}}})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPrivateDomainForPrefersMostSpecific(t *testing.T) {
	private := map[string]model.PrivateDomain{"corp.internal": {Allow: []string{"10.0.0.0/8"}}, "lab.corp.internal": {Allow: []string{"10.9.0.0/16"}}}
	cases := map[string]string{"a.corp.internal": "corp.internal", "x.lab.corp.internal": "lab.corp.internal", "corp.internal": "corp.internal", "notcorp.internal": "", "example.com": ""}
	for host, want := range cases {
		if got, _ := PrivateDomainFor(host, private); got != want {
			t.Errorf("%s: got %q want %q", host, got, want)
		}
	}
}

func TestReadServerPrivateYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	data := `version: 1
domains:
  - apps.example.com
  - corp.internal
private:
  corp.internal:
    allow: [10.0.0.0/8, 100.64.0.0/10]
    tls:
      mode: acme
      directory: https://vault.corp.internal:8200/v1/pki/acme/directory
      ca: /etc/hostlier/tls/corp-root.pem
      eab:
        keyId: hostlier
        macKeyFile: /etc/hostlier/tls/eab.key
`
	os.WriteFile(path, []byte(data), 0644)
	s, err := ReadServer(path)
	if err != nil {
		t.Fatal(err)
	}
	p := s.Private["corp.internal"]
	if p.TLS.Mode != "acme" || p.TLS.EAB == nil || p.TLS.EAB.KeyID != "hostlier" || len(p.Allow) != 2 {
		t.Fatalf("decoded private policy = %+v", p)
	}
	// Strict decoding still rejects unknown fields inside private policies.
	os.WriteFile(path, []byte(strings.Replace(data, "mode: acme", "mode: acme\n      email: ops@example.com", 1)), 0644)
	if _, err := ReadServer(path); err == nil {
		t.Fatal("unknown private TLS field accepted")
	}
}

func TestInternalExposureValidatesLikePublicRoutes(t *testing.T) {
	base := model.Project{Version: 2, Name: "admin", Workload: "service", Source: &model.Source{Image: "nginx:1"}, Endpoint: &model.Endpoint{Exposure: "internal", Port: 80, Route: "https://admin.corp.internal"}}
	if _, err := ValidateProject(base); err != nil {
		t.Fatalf("internal endpoint rejected: %v", err)
	}
	worker := base
	worker.Workload = "worker"
	if _, err := ValidateProject(worker); err == nil {
		t.Fatal("internal worker accepted")
	}
}
