package cli

import (
	"reflect"
	"testing"
)

func TestInvitesRoutesFromAccessGroup(t *testing.T) {
	parsed, err := parseInvocation([]string{"access", "invites", "invite", "web", "a@x.com", "--link"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(parsed.args, []string{"invites", "invite", "web", "a@x.com"}) || parsed.flags["link"] == "" {
		t.Fatalf("%+v", parsed)
	}
}
