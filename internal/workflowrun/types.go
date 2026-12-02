// Package workflowrun shares execution durability between deployment and application workflows and schedules private app pods.
package workflowrun

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"hostlier/pkg/workflowkit"
)

var ErrNotFound = errors.New("workflow run not found")
var ErrConflict = errors.New("workflow execution changed")
var ErrHistoryLimit = errors.New("workflow history limit reached")

// InfraScope declares the exact infrastructure operations and targets approved for a workflow run.
// Omitting InfraScope denies all workflow infrastructure operations (default-deny).
type InfraScope struct {
	Operations []string `json:"operations,omitempty"`
	Apps       []string `json:"apps,omitempty"`
	Resources  []string `json:"resources,omitempty"`
}

// ReconcileStepRequest records an operator's explicit inspection decision for an interrupted infra-op step.
type ReconcileStepRequest struct {
	StepID   string          `json:"stepId"`
	Decision string          `json:"decision"`
	Output   json.RawMessage `json:"output,omitempty"`
}

// Start binds one actor's request identity to immutable installed code and public limits.
type Start struct {
	RequestID string          `json:"requestId"`
	Package   string          `json:"package"`
	Digest    string          `json:"digest"`
	Input     json.RawMessage `json:"input"`
	CPU       string          `json:"cpu,omitempty"`
	Memory    string          `json:"memory,omitempty"`
	Timeout   int             `json:"timeoutSeconds,omitempty"`
	Infra     *InfraScope     `json:"infra,omitempty"`
}

// Run is a small encrypted execution record; activity state and history have separate rows.
type Run struct {
	Kind         string          `json:"kind,omitempty"`
	OperationID  string          `json:"operationId,omitempty"`
	Application  string          `json:"application,omitempty"`
	ID           string          `json:"id"`
	Owner        string          `json:"owner"`
	Request      Start           `json:"request"`
	Name         string          `json:"name,omitempty"`
	Version      string          `json:"version,omitempty"`
	Status       string          `json:"status"`
	Outcome      string          `json:"outcome,omitempty"`
	Revision     int64           `json:"revision"`
	Steps        int             `json:"steps"`
	Attempt      int             `json:"attempt"`
	Recoveries   int             `json:"recoveries"`
	ReadyAt       int64                        `json:"readyAt,omitempty"`
	WakeAt        int64                        `json:"wakeAt,omitempty"`
	WaitingSignal string                       `json:"waitingSignal,omitempty"`
	Signals       map[string][]json.RawMessage `json:"signals,omitempty"`
	HistoryBytes  int64                        `json:"historyBytes"`
	CreatedAt    int64           `json:"createdAt"`
	UpdatedAt    int64           `json:"updatedAt"`
	Result       json.RawMessage `json:"result,omitempty"`
	Code         string          `json:"code,omitempty"`
}

// Step retains only one activity's inputs, output and latest acknowledged checkpoint.
type Step struct {
	Recovery    string          `json:"recovery,omitempty"`
	ResourceKey string          `json:"resourceKey,omitempty"`
	PlanID      string          `json:"planId,omitempty"`
	Digest      string          `json:"digest,omitempty"`
	Index       int             `json:"index"`
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Input       json.RawMessage `json:"input"`
	ResumeSafe  bool            `json:"resumeSafe"`
	Status      string          `json:"status"`
	Attempt     int             `json:"attempt"`
	Checkpoint  json.RawMessage `json:"checkpoint,omitempty"`
	Output      json.RawMessage `json:"output,omitempty"`
}

// Event is an append-only private history record, also used for offline playback.
type Event struct {
	Version  int             `json:"version"`
	RunID    string          `json:"runId"`
	Sequence int64           `json:"sequence"`
	Time     int64           `json:"time"`
	Kind     string          `json:"kind"`
	Step     string          `json:"step,omitempty"`
	Attempt  int             `json:"attempt,omitempty"`
	Data     json.RawMessage `json:"data,omitempty"`
}

// View is safe to return without disclosing workflow inputs, outputs or checkpoints.
type View struct {
	Kind        string `json:"kind"`
	OperationID string `json:"operationId,omitempty"`
	Application string `json:"application,omitempty"`
	ID          string `json:"id"`
	Package     string `json:"package"`
	Digest      string `json:"digest"`
	Name        string `json:"name,omitempty"`
	Version     string `json:"version,omitempty"`
	Status      string `json:"status"`
	Code        string `json:"code,omitempty"`
	Attempt     int    `json:"attempt"`
	Recoveries  int    `json:"recoveries,omitempty"`
	Steps       int    `json:"steps"`
	Revision      int64  `json:"revision"`
	WakeAt        int64       `json:"wakeAt,omitempty"`
	WaitingSignal string      `json:"waitingSignal,omitempty"`
	Infra         *InfraScope `json:"infra,omitempty"`
	CreatedAt     int64       `json:"createdAt"`
	UpdatedAt     int64       `json:"updatedAt"`
}

// Public returns metadata only; history export is the explicit private-data read.
func (r Run) Public() View {
	return View{Kind: r.ExecutionKind(), OperationID: r.OperationID, Application: r.Application, ID: r.ID, Package: r.Request.Package, Digest: r.Request.Digest, Name: r.Name, Version: r.Version, Status: r.Status, Code: r.Code, Attempt: r.Attempt, Recoveries: r.Recoveries, Steps: r.Steps, Revision: r.Revision, WakeAt: r.WakeAt, WaitingSignal: r.WaitingSignal, Infra: r.Request.Infra, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}

// Journal commits run transitions, optional activity state and history atomically.
type Journal interface {
	GetWorkflowRun(string) (Run, error)
	WorkflowRuns(string, bool, int) ([]Run, error)
	WorkflowStep(string, int) (*Step, error)
	CommitWorkflow(*Run, *Step, Event) error
	WorkflowHistory(string, int64, int) ([]Event, error)
}

// Executor creates a private pod for the entire workflow, with controller-owned transport.
type Executor interface {
	Prepare(context.Context, Run) error
	Execute(context.Context, Run, io.Reader, io.Writer) error
	Cleanup(context.Context, Run) error
	Release(Run) error
}

// event describes one transition before the journal assigns its sequence and timestamp.
func event(kind string, step *Step, data json.RawMessage) Event {
	e := Event{Kind: kind, Data: data}
	// Activity transitions carry the attempt identity independently of pod attempts.
	if step != nil {
		e.Step, e.Attempt = step.ID, step.Attempt
	}
	return e
}

// validData enforces the same bounded JSON contract on both sides of the private pipe.
func validData(data json.RawMessage) bool {
	return len(data) < workflowkit.MaxMessageBytes/2 && json.Valid(data)
}

// ExecutionKind preserves the kind of app runs recorded before explicit driver selection.
func (r Run) ExecutionKind() string {
	// Missing kind belongs to the original private-pod execution format.
	if r.Kind == "" {
		return Application
	}
	return r.Kind
}

const (
	// CronHTTPKind identifies controller-managed durable HTTP cron workflow executions.
	CronHTTPKind = "cron-http"
	// CronContainerKind identifies durable workflow records automatically created for container cron executions.
	CronContainerKind = "cron-container"
)

// ScheduleHTTP stores an approved HTTP/API target for a controller-managed cron workflow.
type ScheduleHTTP struct {
	Method         string            `json:"method"`
	URL            string            `json:"url"`
	Headers        map[string]string `json:"headers,omitempty"`
	Body           string            `json:"body,omitempty"`
	TimeoutSeconds int               `json:"timeoutSeconds,omitempty"`
}

// ScheduleSecretRef binds a cron secret placeholder to a pinned encrypted controller secret revision.
type ScheduleSecretRef struct {
	Name     string `json:"name"`
	Revision string `json:"revision"`
}

// ScheduleRun records one workflow execution started by a durable cron schedule.
type ScheduleRun struct {
	ID          string `json:"id"`
	Trigger     string `json:"trigger"`
	CreatedAt   string `json:"createdAt"`
	ScheduledAt string `json:"scheduledAt,omitempty"`
}

// Schedule persists an approved workflow- or HTTP-backed cron registration in the encrypted workflow journal.
type Schedule struct {
	Driver         string                       `json:"driver,omitempty"`
	Target         string                       `json:"target"`
	App            string                       `json:"app"`
	Job            string                       `json:"job,omitempty"`
	Owner          string                       `json:"owner"`
	Revision       string                       `json:"revision"`
	Schedule       string                       `json:"schedule"`
	TimeZone       string                       `json:"timeZone"`
	Paused         bool                         `json:"paused"`
	Package        string                       `json:"package,omitempty"`
	Digest         string                       `json:"digest,omitempty"`
	Input          json.RawMessage              `json:"input,omitempty"`
	HTTP           *ScheduleHTTP                `json:"http,omitempty"`
	SecretRefs     map[string]ScheduleSecretRef `json:"secretRefs,omitempty"`
	CPU            string                       `json:"cpu,omitempty"`
	Memory         string                       `json:"memory,omitempty"`
	TimeoutSeconds int                          `json:"timeoutSeconds,omitempty"`
	NextRunAt      int64                        `json:"nextRunAt"`
	LastRunAt      int64                        `json:"lastRunAt,omitempty"`
	LastRunID      string                       `json:"lastRunId,omitempty"`
	RecentRuns     []ScheduleRun                `json:"recentRuns,omitempty"`
}
