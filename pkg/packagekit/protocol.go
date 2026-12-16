package packagekit

import (
	"bytes"
	"encoding/json"
	"errors"
	"hostlier/pkg/workflow"
	"io"
)

// decode rejects unsupported protocol versions, actions and extra request documents.
func decode(data []byte) (workflow.Request, error) {
	var req workflow.Request
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	// Exact decoding prevents trailing commands and silent schema mismatches.
	if decoder.Decode(&req) != nil || decoder.Decode(new(any)) != io.EOF {
		return req, errors.New("invalid package request")
	}
	// The key binds effects to one controller-selected operation identity.
	if req.Version != 1 || req.Key == "" {
		return req, errors.New("invalid package protocol")
	}
	// Only these lifecycle actions belong to protocol version one.
	switch req.Action {
	// Only the opted-in PostgreSQL package can consume a retained ownership receipt.
	case "purge":
		// Reject unrelated handlers before dispatching this destructive action.
		if req.Step.Package == "postgres" && req.Step.Config["dropOnPurge"] == true && len(req.Previous) > 0 {
			return req, nil
		}
	// Other packages keep their existing lifecycle contract.
	case "plan", "apply", "inspect", "reconcile":
		return req, nil
	}
	return req, errors.New("unsupported package action")
}

// validResponse prevents output publication before completed authoritative inspection.
func validResponse(action string, response workflow.Response) bool {
	// Every protocol response belongs to the negotiated schema.
	if response.Version != 1 {
		return false
	}
	// A purge acknowledges absence without publishing credentials or a new result.
	if action == "purge" || response.Purged {
		return action == "purge" && response.Purged && response.Prepared == nil && response.Result == nil && response.Inspection == nil
	}
	// Actions have mutually exclusive success shapes.
	switch action {
	// Planning publishes protected review state only.
	case "plan":
		return validPlanResponse(response)
	// Application publishes the complete private execution result.
	case "apply":
		return validApplyResponse(response)
	// Observation publishes only authoritative lifecycle evidence.
	case "inspect", "reconcile":
		return validInspectResponse(response)
	}
	return false
}

// validPlanResponse accepts only protected review state before any provisioning result.
func validPlanResponse(response workflow.Response) bool {
	return response.Prepared != nil && response.Result == nil && response.Inspection == nil
}

// validApplyResponse accepts complete private state or a proven not-started rollback marker.
func validApplyResponse(response workflow.Response) bool {
	// Clean pre-mutation failures carry only a not-started observation without outputs.
	if response.Inspection != nil {
		return response.Result == nil && response.Prepared == nil && response.Inspection.Status == workflow.NotStarted && response.Inspection.Valid()
	}
	return response.Result != nil && response.Prepared == nil && workflow.ValidResult(*response.Result)
}

// validInspectResponse enforces authoritative status and private result validation together.
func validInspectResponse(response workflow.Response) bool {
	return response.Inspection != nil && response.Inspection.Valid() && response.Prepared == nil && response.Result == nil
}
