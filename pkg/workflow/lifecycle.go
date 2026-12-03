package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"slices"
)

// ErrNotStarted indicates that Apply failed before causing external side effects
// or after confirming a clean rollback, allowing the controller to release its lock.
var ErrNotStarted = errors.New("package execution failed before creating external effects")

var reasonCode = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// NotStartedError pairs ErrNotStarted with an optional static, secret-free reason code.
type NotStartedError struct {
	Reason string
	Err    error
}

// Error returns a bounded message without exposing raw provider diagnostics.
func (e *NotStartedError) Error() string {
	// Include only a validated static snake_case reason identifier.
	if ValidReason(e.Reason) {
		return ErrNotStarted.Error() + ": " + e.Reason
	}
	return ErrNotStarted.Error()
}

// Unwrap lets errors.Is match both ErrNotStarted and any wrapped inner error.
func (e *NotStartedError) Unwrap() []error {
	return []error{ErrNotStarted, e.Err}
}

// NotStartedReason builds an ErrNotStarted carrying only a validated static reason code.
func NotStartedReason(reason string, err error) error {
	// Drop non-conforming tokens so arbitrary diagnostics can never escape.
	if !ValidReason(reason) {
		reason = ""
	}
	return &NotStartedError{Reason: reason, Err: err}
}

// ReasonOf returns the validated public reason code attached to an ErrNotStarted error.
func ReasonOf(err error) string {
	var target *NotStartedError
	// Return only validated static reason codes.
	if errors.As(err, &target) && ValidReason(target.Reason) {
		return target.Reason
	}
	return ""
}

// ValidReason accepts only short lowercase snake_case static reason codes.
func ValidReason(reason string) bool {
	return reasonCode.MatchString(reason)
}

// InspectStatus describes authoritative observations without authorizing a mutation.
type InspectStatus string

const (
	// Completed means the approved outcome and ownership were independently verified.
	Completed InspectStatus = "completed"
	// NotStarted means absence of all effects was proven and apply may safely begin.
	NotStarted InspectStatus = "not_started"
	// Uncertain requires operator investigation and must never trigger blind replay.
	Uncertain InspectStatus = "uncertain"
)

// Inspection returns private outputs only after the approved outcome is verified.
type Inspection struct {
	Status InspectStatus `json:"status"`
	Result *Result       `json:"result,omitempty"`
	Reason string        `json:"reason,omitempty"`
}

// Inspector is an optional read-only lifecycle extension to Runner.
type Inspector interface {
	// Inspect observes approved effects without performing package mutations.
	Inspect(context.Context, Request) (Inspection, error)
}

// Valid rejects unproven outputs and incomplete completed observations.
func (i Inspection) Valid() bool {
	// Static reason codes are permitted only on NotStarted observations and must be bounded.
	if i.Reason != "" && (i.Status != NotStarted || !ValidReason(i.Reason)) {
		return false
	}
	// Completed observations alone may publish private outputs.
	if i.Status == Completed {
		return i.Result != nil && ValidResult(*i.Result)
	}
	return (i.Status == NotStarted || i.Status == Uncertain) && i.Result == nil
}

// Capability describes an executable package's versioned public contract.
type Capability struct {
	ProjectOriginEnv  string         `json:"projectOriginEnv,omitempty"`
	ProjectPackageEnv []string       `json:"projectPackageEnv,omitempty"`
	Hooks             []string       `json:"hooks,omitempty"`
	Update            bool           `json:"update,omitempty"`
	KnownInputs       bool           `json:"knownInputs,omitempty"`
	Version           int            `json:"version"`
	Name              string         `json:"name"`
	Inspect           bool           `json:"inspect"`
	ConfigSchema      map[string]any `json:"configSchema"`
	SecretAliases     []string       `json:"secretAliases,omitempty"`
	OutputSchema      map[string]any `json:"outputSchema"`
	Outputs           []string       `json:"outputs"`
}

// OutputNames returns the explicit binding names, or the public schema's properties when omitted.
func (c Capability) OutputNames() []string {
	// Explicit encoders may map a typed result to a different set of binding names.
	if c.Outputs != nil {
		return slices.Clone(c.Outputs)
	}
	// Normalize both typed Go maps and JSON-decoded metadata.
	raw, err := json.Marshal(c.OutputSchema["properties"])
	var properties map[string]json.RawMessage
	// An opaque result type has no implicit binding names.
	if err != nil || json.Unmarshal(raw, &properties) != nil {
		return nil
	}
	return slices.Sorted(maps.Keys(properties))
}
