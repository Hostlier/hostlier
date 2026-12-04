package runtime

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hostlier/internal/dockerlogin"
)

// registryLoginFixture gives the runtime an isolated on-disk Docker login.
func registryLoginFixture(t *testing.T, authority string, c dockerlogin.Credential) *Runtime {
	t.Helper()
	directory := t.TempDir()
	raw, _ := json.Marshal(map[string]any{"auths": map[string]any{authority: c}})
	if err := os.WriteFile(filepath.Join(directory, "config.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return &Runtime{options: Options{DockerLogin: &dockerlogin.Source{Directory: directory}}, web: &http.Client{}}
}

// TestDockerLoginAuthenticatedResolution exercises actual TLS challenge exchange using saved Docker login.
func TestDockerLoginAuthenticatedResolution(t *testing.T) {
	var endpoint string
	tokenRequests := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			user, password, ok := r.BasicAuth()
			if !ok || user != "alice" || password != "secret" || r.URL.Query().Get("scope") != "repository:team/private:pull" {
				t.Error("incorrect registry token authority")
			}
			tokenRequests++
			io.WriteString(w, `{"token":"registry-access"}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer registry-access" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+endpoint+`/token",service="fixture"`)
			w.WriteHeader(401)
			return
		}
		serveImageFixture(w, r)
	}))
	defer server.Close()
	endpoint = server.URL
	authority := strings.TrimPrefix(endpoint, "https://")
	r := registryLoginFixture(t, authority, dockerlogin.Credential{Username: "alice", Password: "secret"})
	r.web = server.Client()
	info, err := r.InspectImage(context.Background(), authority+"/team/private:latest")
	if err != nil || tokenRequests != 1 || !strings.HasSuffix(info.Digest, fixtureDigest(fixtureManifest())) {
		t.Fatal("authenticated resolution failed", err)
	}
}

// TestDockerIdentityTokenExchange verifies device-login refresh tokens are exchanged by POST, never Basic auth.
func TestDockerIdentityTokenExchange(t *testing.T) {
	var endpoint string
	// The real TLS endpoint observes the authentication protocol at the wire boundary.
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A private manifest first requests a registry token.
		if r.URL.Path != "/token" {
			// The exchanged access token must authorize the second manifest request.
			if r.Header.Get("Authorization") == "Bearer access" {
				serveImageFixture(w, r)
				return
			}
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+endpoint+`/token",service="fixture"`)
			w.WriteHeader(401)
			return
		}
		r.ParseForm()
		// The refresh token belongs in the form body and is never persisted or sent as a Basic password.
		if r.Method != "POST" || r.Form.Get("refresh_token") != "refresh" || r.Form.Get("grant_type") != "refresh_token" || r.Header.Get("Authorization") != "" {
			t.Error("wrong identity token exchange")
		}
		io.WriteString(w, `{"access_token":"access","refresh_token":"ignored-rotation"}`)
	}))
	defer server.Close()
	endpoint = server.URL
	authority := strings.TrimPrefix(endpoint, "https://")
	r := registryLoginFixture(t, authority, dockerlogin.Credential{IdentityToken: "refresh"})
	r.web = server.Client()
	before, _ := os.ReadFile(filepath.Join(r.options.DockerLogin.Directory, "config.json"))
	_, err := r.InspectImage(context.Background(), authority+"/app:tag")
	// Device-login credentials must work for tag resolution as well as daemon pulls.
	if err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(filepath.Join(r.options.DockerLogin.Directory, "config.json"))
	// Token refresh must not modify the user's original refresh token or config.
	if string(before) != string(after) {
		t.Fatal("identity token config was rewritten")
	}
}

// TestRegistryCredentialOriginAndRedirectIsolation blocks challenge and redirect credential exfiltration.
func TestRegistryCredentialOriginAndRedirectIsolation(t *testing.T) {
	// Ports, userinfo and lookalike domains must not inherit the registry's trusted origin.
	for _, target := range []string{"https://ghcr.io:444/token", "https://ghcr.io.attacker.test/token", "https://user@ghcr.io/token"} {
		parsed, _ := url.Parse(target)
		// The approved authority is exact, including its port and absence of URL credentials.
		if approvedTokenOrigin(parsed, "ghcr.io", "") {
			t.Fatal("unapproved token origin accepted")
		}
	}
	var endpoint string
	// The real TLS endpoint observes the authentication protocol at the wire boundary.
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Following even a same-host redirect could forward credentials to an unrelated endpoint.
		if r.URL.Path == "/leak" {
			t.Error("credential-bearing redirect followed")
			return
		}
		http.Redirect(w, r, endpoint+"/leak", http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	endpoint = server.URL
	authority := strings.TrimPrefix(endpoint, "https://")
	r := registryLoginFixture(t, authority, dockerlogin.Credential{Username: "alice", Password: "secret"})
	r.web = server.Client()
	_, err := r.InspectImage(context.Background(), authority+"/app:tag")
	// A redirect must fail instead of delivering registry credentials to another route.
	if err == nil {
		t.Fatal("redirect accepted")
	}
}
