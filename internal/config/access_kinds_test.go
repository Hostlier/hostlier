package config

import (
	"reflect"
	"strings"
	"testing"

	"hostlier/internal/model"
)

func decodeValidate(t *testing.T, doc string) (model.Project, error) {
	t.Helper()
	input, err := DecodeProjectSources([]byte(doc), "")
	if err != nil {
		t.Fatal(err)
	}
	return ValidateProject(input.Project)
}

const functionDoc = `version: 2
kind: function
name: fn
source:
  image: ghcr.io/example/fn:v1
endpoint:
  exposure: public
  route: https://api.example.com/fn
`

func TestAccessOnFunctionsAndConflicts(t *testing.T) {
	p, err := decodeValidate(t, functionDoc+"access:\n  mode: invite\n")
	if err != nil || !model.InviteOnly(p) {
		t.Fatal(err)
	}
	cases := map[string]string{
		"hmac":           "auth:\n  mode: hmac\n  secret: secret://hook\naccess:\n  mode: invite\n",
		"bearer-browser": "auth:\n  mode: bearer\n  secret: secret://fn-token\naccess:\n  mode: invite\n  clients: [browser]\n",
		"unknown-client": "access:\n  mode: invite\n  clients: [robot]\n",
		"empty-clients":  "access:\n  mode: invite\n  clients: []\n",
		"public-clients": "access:\n  mode: public\n  clients: [token]\n",
	}
	for name, extra := range cases {
		if _, err := decodeValidate(t, functionDoc+extra); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := decodeValidate(t, functionDoc+"auth:\n  mode: bearer\n  secret: secret://fn-token\naccess:\n  mode: invite\n"); err != nil {
		t.Fatalf("bearer with default token clients: %v", err)
	}
}

func TestAccessClientsCanonicalOrder(t *testing.T) {
	p, err := ValidateProject(accessProject(&model.AccessPolicy{Mode: "invite", Clients: []string{"token", "browser", "token"}}))
	if err != nil || !reflect.DeepEqual(p.Access.Clients, []string{"browser", "token"}) {
		t.Fatal(p.Access, err)
	}
}

func TestAccessOnGRPCAndPolicyEndpoints(t *testing.T) {
	doc := `version: 2
name: engine
source:
  image: ghcr.io/example/engine:v1
endpoints:
  rpc:
    port: 50051
    exposure: public
    route: https://grpc.example.com
    protocol: grpc
health:
  exec: ["true"]
access:
  mode: invite
`
	p, err := decodeValidate(t, doc)
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range model.EndpointProjects(p) {
		if got := model.AccessClients(p, route); !reflect.DeepEqual(got, []string{"token"}) {
			t.Fatalf("gRPC default clients: %v", got)
		}
	}
	if _, err := decodeValidate(t, doc+"  clients: [browser]\n"); err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("browser-only gRPC accepted: %v", err)
	}
}

func TestAccessStillRejectedOnCronAndMemory(t *testing.T) {
	for _, kind := range []string{model.CronKind, "memory"} {
		p := accessProject(&model.AccessPolicy{Mode: "invite"})
		p.Kind = kind
		if _, err := ValidateProject(p); err == nil {
			t.Errorf("%s access accepted", kind)
		}
	}
}
