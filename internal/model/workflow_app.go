package model

import "context"

const (
	// WorkflowKind identifies a consolidated durable workflow deployment (.hostlier kind: workflow).
	WorkflowKind = "workflow"
	// WorkflowAPIAddress is the controller loopback listener backing user-exposed workflow HTTP APIs.
	WorkflowAPIAddress = "127.0.0.1:7466"
)

// WorkflowAPIAuth reuses FunctionAuth for gateway authentication on exposed durable workflow APIs.
type WorkflowAPIAuth = FunctionAuth

// WorkflowAPI exposes a durable workflow over an HTTPS route owned by Hostlier.
type WorkflowAPI struct {
	Route           string           `json:"route" yaml:"route"`
	Auth            *WorkflowAPIAuth `json:"auth,omitempty" yaml:"auth,omitempty"`
	SyncWaitSeconds int              `json:"syncWaitSeconds,omitempty" yaml:"syncWaitSeconds,omitempty"`
	AllowSignals    bool             `json:"allowSignals,omitempty" yaml:"allowSignals,omitempty"`
	AllowCancel     bool             `json:"allowCancel,omitempty" yaml:"allowCancel,omitempty"`
}

// IsWorkflowApp reports whether a project declares a consolidated durable workflow workload.
func IsWorkflowApp(p Project) bool { return p.Kind == WorkflowKind }

// WorkflowAppTarget returns the pinned Go workflow target for a kind: workflow project.
func WorkflowAppTarget(p Project) *CronWorkflow {
	// Only kind: workflow projects with an explicit workflow source declare a standalone durable workflow.
	if p.Kind == WorkflowKind && p.Source != nil {
		return p.Source.Workflow
	}
	return nil
}

// HasWorkflowAPI reports whether a workflow project exposes a public/authenticated HTTP API route.
func HasWorkflowAPI(p Project) bool { return p.Kind == WorkflowKind && p.API != nil && p.API.Route != "" }

// HasWorkflowSchedule reports whether a workflow project also declares a recurring cron schedule.
func HasWorkflowSchedule(p Project) bool { return p.Kind == WorkflowKind && p.Schedule != "" }

// RouteRuntime optionally publishes route-only HTTPS edge rules pointing to controller-owned loopback gateways.
type RouteRuntime interface {
	PublishRoute(ctx context.Context, spec Project, upstream string) error
	RemoveRoute(ctx context.Context, name string) error
}
