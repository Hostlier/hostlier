package model

import "context"

const CronKind = "cron"

// CronHTTP defines an outbound API/HTTP request executed as a durable workflow on a schedule.
type CronHTTP struct {
	Method         string            `json:"method,omitempty" yaml:"method,omitempty"`
	URL            string            `json:"url" yaml:"url"`
	Headers        map[string]string `json:"headers,omitempty" yaml:"headers,omitempty"`
	Body           string            `json:"body,omitempty" yaml:"body,omitempty"`
	TimeoutSeconds int               `json:"timeoutSeconds,omitempty" yaml:"timeoutSeconds,omitempty"`
}

// CronWorkflow targets an installed Go workflow package on a cron schedule.
type CronWorkflow struct {
	Package        string `json:"package" yaml:"package"`
	Digest         string `json:"digest,omitempty" yaml:"digest,omitempty"`
	Input          any    `json:"input,omitempty" yaml:"input,omitempty"`
	TimeoutSeconds int    `json:"timeoutSeconds,omitempty" yaml:"timeoutSeconds,omitempty"`
}

// CronSchedule defines a run-to-completion command, HTTP call, or workflow executed on a schedule.
type CronSchedule struct {
	Schedule string        `json:"schedule" yaml:"schedule"`
	TimeZone string        `json:"timeZone,omitempty" yaml:"timeZone,omitempty"`
	Command  []string      `json:"command,omitempty" yaml:"command,omitempty"`
	Args     []string      `json:"args,omitempty" yaml:"args,omitempty"`
	HTTP     *CronHTTP     `json:"http,omitempty" yaml:"http,omitempty"`
	Workflow *CronWorkflow `json:"workflow,omitempty" yaml:"workflow,omitempty"`
}

// CronWorkflowTarget returns the workflow target for a standalone workflow-backed cron or scheduled workflow.
func CronWorkflowTarget(p Project) *CronWorkflow {
	if (p.Kind == CronKind || p.Kind == WorkflowKind) && p.Source != nil {
		return p.Source.Workflow
	}
	return nil
}

// CronHTTPTarget returns the HTTP target for a standalone HTTP-backed cron.
func CronHTTPTarget(p Project) *CronHTTP {
	if p.Kind == CronKind {
		return p.HTTP
	}
	return nil
}

// IsControllerCron reports whether a standalone cron is scheduled directly by the controller workflow engine.
func IsControllerCron(p Project) bool {
	return CronWorkflowTarget(p) != nil || CronHTTPTarget(p) != nil
}

// HasWorkflowCron reports whether the project declares a standalone or service-attached Go workflow cron.
func HasWorkflowCron(p Project) bool {
	if CronWorkflowTarget(p) != nil {
		return true
	}
	for _, job := range p.Cron {
		if job.Workflow != nil {
			return true
		}
	}
	return false
}

// HasControllerCron reports whether the project declares any controller-scheduled (HTTP or workflow) cron.
func HasControllerCron(p Project) bool {
	if IsControllerCron(p) {
		return true
	}
	for _, job := range p.Cron {
		if job.Workflow != nil || job.HTTP != nil {
			return true
		}
	}
	return false
}

// HasContainerServiceCron reports whether the service declares any container-backed cron jobs.
func HasContainerServiceCron(p Project) bool {
	for _, job := range p.Cron {
		if job.Workflow == nil && job.HTTP == nil {
			return true
		}
	}
	return false
}

// ServiceCronProject projects the primary container's approved settings into a batch workload.
func ServiceCronProject(service Project, schedule CronSchedule) Project {
	if schedule.Workflow != nil {
		return Project{
			Version: 2, Kind: CronKind, Name: service.Name, Source: &Source{Workflow: schedule.Workflow},
			Schedule: schedule.Schedule, TimeZone: schedule.TimeZone,
			Resources: service.Resources, Requests: service.Requests,
		}
	}
	if schedule.HTTP != nil {
		return Project{
			Version: 2, Kind: CronKind, Name: service.Name, HTTP: schedule.HTTP,
			Schedule: schedule.Schedule, TimeZone: schedule.TimeZone,
			Secrets: service.Secrets,
		}
	}
	return Project{
		Version: 2, Kind: CronKind, Name: service.Name, Image: service.Image, Source: &Source{Image: service.Image},
		Schedule: schedule.Schedule, TimeZone: schedule.TimeZone, Command: schedule.Command, Args: schedule.Args,
		Env: service.Env, Secrets: service.Secrets, Configs: service.Configs, Security: service.Security,
		Resources: service.Resources, Requests: service.Requests, Shutdown: service.Shutdown,
	}
}

// CronRun exposes job state without exposing Kubernetes manifests or credentials.
type CronRun struct {
	ID          string `json:"id"`
	Status      string `json:"status"`
	Trigger     string `json:"trigger"`
	CreatedAt   string `json:"createdAt"`
	ScheduledAt string `json:"scheduledAt,omitempty"`
	FinishedAt  string `json:"finishedAt,omitempty"`
}

// CronRuntime manages scheduled batch workloads on a capable runtime.
type CronRuntime interface {
	DeployCron(context.Context, Project, DeployContext) (Deployment, error)
	CronAction(context.Context, string, string, string, string) (string, error)
	CronRuns(context.Context, string) ([]CronRun, error)
	CronLogs(context.Context, string, string, int) (string, error)
}

// ServiceCronRuntime reconciles schedules independently of service pod lifecycles.
type ServiceCronRuntime interface {
	CronRuntime
	ReconcileServiceCrons(context.Context, Project, DeployContext) error
	ServiceCronStatus(context.Context, string) (string, error)
}
