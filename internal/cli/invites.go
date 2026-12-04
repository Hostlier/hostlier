package cli

import (
	"net/url"

	"hostlier/internal/model"
)

const invitesUsage = "Usage: invites list APP | invite APP EMAIL [--link] [--tokens] | revoke APP EMAIL | grant-tokens APP EMAIL | revoke-tokens APP EMAIL | token APP EMAIL [--ttl 30d|never] [--name NAME] | tokens APP | revoke-token APP TOKEN_ID"

// invites is spelled separately from the "access" command group, which already owns credentials and approvals.
func (s *session) invites() error {
	args := s.parsed.args
	usage := model.Err("ARGUMENTS", invitesUsage)
	if (s.flags["link"] != "" || s.flags["tokens"] != "") && s.sub != "invite" {
		return usage
	}
	if (s.flags["ttl"] != "" || s.flags["name"] != "") && s.sub != "token" {
		return usage
	}
	base := "/v1/app-access/" + url.PathEscape(s.target)
	var result any
	var err error
	switch {
	case s.sub == "list" && len(args) == 3:
		err = s.request("GET", base+"/invites", nil, &result)
	case s.sub == "invite" && len(args) == 4:
		err = s.request("POST", base+"/invites", map[string]any{"email": args[3], "link": s.flags["link"] != "", "tokens": s.flags["tokens"] != ""}, &result)
	case s.sub == "revoke" && len(args) == 4:
		err = s.request("DELETE", base+"/invites/"+url.PathEscape(args[3]), nil, &result)
	case s.sub == "grant-tokens" && len(args) == 4:
		err = s.request("PUT", base+"/invites/"+url.PathEscape(args[3])+"/tokens", nil, &result)
	case s.sub == "revoke-tokens" && len(args) == 4:
		err = s.request("DELETE", base+"/invites/"+url.PathEscape(args[3])+"/tokens", nil, &result)
	case s.sub == "token" && len(args) == 4:
		// The response carries the secret exactly once; it is printed and never cached.
		err = s.request("POST", base+"/tokens", map[string]any{"email": args[3], "ttl": s.flags["ttl"], "name": s.flags["name"]}, &result)
	case s.sub == "tokens" && len(args) == 3:
		err = s.request("GET", base+"/tokens", nil, &result)
	case s.sub == "revoke-token" && len(args) == 4:
		err = s.request("DELETE", base+"/tokens/"+url.PathEscape(args[3]), nil, &result)
	default:
		return usage
	}
	if err != nil {
		return err
	}
	return s.print(result)
}
