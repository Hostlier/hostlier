package cli

import (
	"net/url"

	"hostlier/internal/model"
)

// invites is spelled separately from the "access" command group, which already owns credentials and approvals.
func (s *session) invites() error {
	args := s.parsed.args
	usage := model.Err("ARGUMENTS", "Usage: invites list APP | invite APP EMAIL [--link] | revoke APP EMAIL")
	if s.flags["link"] != "" && s.sub != "invite" {
		return usage
	}
	var result any
	var err error
	switch {
	case s.sub == "list" && len(args) == 3:
		err = s.request("GET", "/v1/app-access/"+url.PathEscape(s.target)+"/invites", nil, &result)
	case s.sub == "invite" && len(args) == 4:
		err = s.request("POST", "/v1/app-access/"+url.PathEscape(s.target)+"/invites", map[string]any{"email": args[3], "link": s.flags["link"] != ""}, &result)
	case s.sub == "revoke" && len(args) == 4:
		err = s.request("DELETE", "/v1/app-access/"+url.PathEscape(s.target)+"/invites/"+url.PathEscape(args[3]), nil, &result)
	default:
		return usage
	}
	if err != nil {
		return err
	}
	return s.print(result)
}
