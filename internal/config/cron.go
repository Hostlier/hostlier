package config

import (
	"encoding/json"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"hostlier/internal/model"
)

var workflowDigestRE = regexp.MustCompile(`^[a-f0-9]{64}$`)
var httpHeaderRE = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// validateCronProject checks standalone cron fields and delegates to the chosen target validator.
func validateCronProject(p model.Project) (model.Project, error) {
	if p.Version != 2 {
		return p, invalid("kind: cron requires version 2")
	}
	if hasDisallowedCronServiceFields(p) {
		return p, invalid("Cron jobs do not accept service, routing, health or replica settings")
	}
	if hasDisallowedCronWorkloadFields(p) {
		return p, invalid("Standalone cron jobs do not accept sidecars, persistent volumes, dependencies, workflows or exports")
	}
	if p.Auth != nil || p.IdleTimeout != "" || p.TimeoutSeconds != 0 {
		return p, invalid("auth, idleTimeout and timeoutSeconds require kind: function")
	}
	if p.API != nil {
		return p, invalid("api requires kind: workflow")
	}
	schedule, err := normalizeCronSchedule(model.CronSchedule{Schedule: p.Schedule, TimeZone: p.TimeZone})
	if err != nil {
		return p, err
	}
	p.Schedule, p.TimeZone = schedule.Schedule, schedule.TimeZone
	if p.HTTP != nil {
		return validateHTTPCronProject(p)
	}
	if p.Source != nil && p.Source.Workflow != nil {
		return validateWorkflowCronProject(p)
	}
	return validateContainerCronProject(p)
}

func hasDisallowedCronServiceFields(p model.Project) bool {
	return hasDisallowedCronEndpointFields(p) || hasDisallowedCronReplicaFields(p)
}

func hasDisallowedCronEndpointFields(p model.Project) bool {
	return p.Workload != "" || p.Port != 0 || p.Endpoint != nil || len(p.Endpoints) != 0 || p.PrimaryEndpoint != "" || p.Route != ""
}

func hasDisallowedCronReplicaFields(p model.Project) bool {
	return p.Proxy != nil || p.Health != nil || p.Replicas != nil || p.Autoscaling != nil || p.SleepAfter != ""
}

func hasDisallowedCronWorkloadFields(p model.Project) bool {
	if len(p.Cron) != 0 || len(p.Sidecars) != 0 || len(p.Volumes) != 0 || len(p.Dependencies) != 0 || len(p.Bindings) != 0 {
		return true
	}
	return p.Workflow != nil || p.Fused != nil || len(p.Exports) != 0 || p.NamespaceImage != "" || p.Required != nil
}

func validateContainerCronProject(p model.Project) (model.Project, error) {
	if err := validateProcessCommand(p); err != nil {
		return p, err
	}
	if p.Requests != nil {
		if err := validateRequests(p); err != nil {
			return p, err
		}
	}
	return runProjectValidators(p,
		normalizeSource, validateProjectIdentity, validateProjectResources, validateProjectLimits,
		validateProjectEnvironment, validateProjectSecrets, validateManagedConfigs, validateContainerSecurity,
	)
}

func runProjectValidators(p model.Project, validators ...func(model.Project) (model.Project, error)) (model.Project, error) {
	var err error
	for _, validate := range validators {
		if p, err = validate(p); err != nil {
			return p, err
		}
	}
	return p, nil
}

func hasDisallowedHTTPCronFields(p model.Project) bool {
	if p.Source != nil || p.Image != "" || len(p.Command) != 0 || len(p.Args) != 0 || len(p.Env) != 0 {
		return true
	}
	return len(p.Configs) != 0 || p.Security != nil || p.Shutdown != nil || p.Resources != nil || p.Requests != nil
}

func validateHTTPCronProject(p model.Project) (model.Project, error) {
	if hasDisallowedHTTPCronFields(p) {
		return p, invalid("HTTP cron jobs do not accept container source, command, env, configs, resources or security settings")
	}
	var err error
	if p.HTTP, err = normalizeCronHTTP(p.HTTP); err != nil {
		return p, err
	}
	return runProjectValidators(p, validateProjectIdentity, validateProjectLimits, validateProjectSecrets)
}

func normalizeCronHTTP(h *model.CronHTTP) (*model.CronHTTP, error) {
	if h == nil {
		return nil, invalid("HTTP cron requires an http target")
	}
	out := *h
	method, err := normalizeCronHTTPMethod(out.Method)
	if err != nil {
		return nil, err
	}
	out.Method = method
	if out.URL, err = normalizeCronHTTPURL(out.URL); err != nil {
		return nil, err
	}
	if err := validateCronHTTPBodyAndTimeout(out); err != nil {
		return nil, err
	}
	if out.Headers, err = normalizeCronHTTPHeaders(out.Headers); err != nil {
		return nil, err
	}
	return &out, nil
}

func normalizeCronHTTPMethod(raw string) (string, error) {
	method := strings.ToUpper(strings.TrimSpace(raw))
	if method == "" {
		return "GET", nil
	}
	switch method {
	case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD":
		return method, nil
	default:
		return "", invalid("HTTP cron method must be GET, POST, PUT, PATCH, DELETE or HEAD")
	}
}

func normalizeCronHTTPURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	parsed, err := url.Parse(trimmed)
	if err != nil || len(trimmed) > 2048 || parsed.Host == "" || parsed.User != nil {
		return "", invalid("HTTP cron url must be a valid http:// or https:// URL without embedded credentials")
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return "", invalid("HTTP cron url must be a valid http:// or https:// URL without embedded credentials")
	}
	return trimmed, nil
}

func validateCronHTTPBodyAndTimeout(out model.CronHTTP) error {
	if len(out.Body) > 64*1024 {
		return invalid("HTTP cron body must be at most 64 KiB")
	}
	if out.Body != "" && (out.Method == "GET" || out.Method == "HEAD") {
		return invalid("GET and HEAD HTTP cron requests cannot include a body")
	}
	if out.TimeoutSeconds < 0 || out.TimeoutSeconds > 300 {
		return invalid("HTTP cron timeoutSeconds must be between 0 and 300 (0 uses the 30-second default)")
	}
	return nil
}

func normalizeCronHTTPHeaders(in map[string]string) (map[string]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	if len(in) > 32 {
		return nil, invalid("HTTP cron accepts at most 32 headers")
	}
	headers := make(map[string]string, len(in))
	for k, v := range in {
		key := strings.TrimSpace(k)
		if !validCronHTTPHeader(key, v) {
			return nil, invalid("Invalid HTTP cron header name or value")
		}
		headers[key] = v
	}
	return headers, nil
}

func validCronHTTPHeader(key, value string) bool {
	if key == "" || len(key) > 128 || !httpHeaderRE.MatchString(key) {
		return false
	}
	return len(value) <= 4096 && !strings.ContainsAny(value, "\r\n")
}

func hasDisallowedWorkflowCronFields(p model.Project) bool {
	if len(p.Command) != 0 || len(p.Args) != 0 || len(p.Env) != 0 || len(p.Secrets) != 0 {
		return true
	}
	return len(p.Configs) != 0 || p.Security != nil || p.Shutdown != nil
}

func validateWorkflowCronProject(p model.Project) (model.Project, error) {
	if hasDisallowedWorkflowCronFields(p) {
		return p, invalid("Workflow cron jobs do not accept container commands, env, secrets, configs or security settings")
	}
	if p.Requests != nil {
		if err := validateRequests(p); err != nil {
			return p, err
		}
	}
	var err error
	if p, err = normalizeSource(p); err != nil {
		return p, err
	}
	if p.Source.Workflow, err = normalizeCronWorkflow(p.Source.Workflow); err != nil {
		return p, err
	}
	return runProjectValidators(p, validateProjectIdentity, validateProjectResources, validateProjectLimits)
}

func normalizeCronWorkflow(w *model.CronWorkflow) (*model.CronWorkflow, error) {
	if w == nil {
		return nil, invalid("Workflow cron requires a workflow target")
	}
	out := *w
	out.Package = strings.TrimSpace(out.Package)
	out.Digest = strings.TrimSpace(out.Digest)
	if err := validateCronWorkflowMeta(out); err != nil {
		return nil, err
	}
	canonical, err := canonicalCronWorkflowInput(out.Input)
	if err != nil {
		return nil, err
	}
	out.Input = canonical
	return &out, nil
}

func validateCronWorkflowMeta(out model.CronWorkflow) error {
	if !nameRE.MatchString(out.Package) || strings.HasSuffix(out.Package, "-") {
		return invalid("Workflow package name must be lowercase letters, digits and hyphens")
	}
	if out.Digest != "" && !workflowDigestRE.MatchString(out.Digest) {
		return invalid("Workflow digest must be a 64-character lowercase SHA-256 hex digest")
	}
	if out.TimeoutSeconds < 0 || out.TimeoutSeconds > 86400 {
		return invalid("Workflow timeoutSeconds must be between 1 and 86400")
	}
	return nil
}

func canonicalCronWorkflowInput(input any) (any, error) {
	if input == nil {
		input = map[string]any{}
	}
	data, err := json.Marshal(input)
	if err != nil || len(data) >= 64*1024 {
		return nil, invalid("Workflow input must be valid JSON smaller than 64 KiB")
	}
	var canonical any
	if err := json.Unmarshal(data, &canonical); err != nil {
		return nil, invalid("Workflow input must be valid JSON")
	}
	return canonical, nil
}

func normalizeCronSchedule(schedule model.CronSchedule) (model.CronSchedule, error) {
	schedule.Schedule = strings.TrimSpace(schedule.Schedule)
	if len(schedule.Schedule) == 0 || len(schedule.Schedule) > 128 || strings.Contains(schedule.Schedule, "TZ=") || strings.HasPrefix(schedule.Schedule, "@every") {
		return schedule, invalid("Specify a Kubernetes cron schedule and a separate timeZone")
	}
	if _, err := cron.ParseStandard(schedule.Schedule); err != nil {
		return schedule, invalid("Invalid cron schedule")
	}
	if schedule.TimeZone == "" {
		schedule.TimeZone = "Etc/UTC"
	}
	if _, err := time.LoadLocation(schedule.TimeZone); err != nil || schedule.TimeZone == "Local" || len(schedule.TimeZone) > 128 {
		return schedule, invalid("Use a named time zone such as Etc/UTC or Europe/London")
	}
	return schedule, nil
}

func validateServiceCron(p model.Project) (model.Project, error) {
	if len(p.Cron) == 0 {
		return p, nil
	}
	if p.Workload == "worker" {
		return p, invalid("cron requires an application service")
	}
	schedules := make(map[string]model.CronSchedule, len(p.Cron))
	for _, name := range slices.Sorted(maps.Keys(p.Cron)) {
		schedule, err := validateServiceCronEntry(p, name, p.Cron[name])
		if err != nil {
			return p, err
		}
		schedules[name] = schedule
	}
	p.Cron = schedules
	return p, nil
}

func validateServiceCronEntry(p model.Project, name string, schedule model.CronSchedule) (model.CronSchedule, error) {
	if !nameRE.MatchString(name) || strings.HasSuffix(name, "-") {
		return schedule, invalid("A cron job name must start with a lowercase letter and end with a letter or digit")
	}
	schedule, err := normalizeCronSchedule(schedule)
	if err != nil {
		return schedule, err
	}
	if countCronTargets(schedule) > 1 {
		return schedule, invalid("Each service cron job must declare only one of command, http or workflow")
	}
	return validateServiceCronTarget(p, schedule)
}

func countCronTargets(schedule model.CronSchedule) int {
	targets := 0
	if schedule.Workflow != nil {
		targets++
	}
	if schedule.HTTP != nil {
		targets++
	}
	if len(schedule.Command) != 0 || len(schedule.Args) != 0 {
		targets++
	}
	return targets
}

func validateServiceCronTarget(p model.Project, schedule model.CronSchedule) (model.CronSchedule, error) {
	var err error
	if schedule.Workflow != nil {
		schedule.Workflow, err = normalizeCronWorkflow(schedule.Workflow)
		return schedule, err
	}
	if schedule.HTTP != nil {
		schedule.HTTP, err = normalizeCronHTTP(schedule.HTTP)
		return schedule, err
	}
	if len(schedule.Command) == 0 || strings.TrimSpace(schedule.Command[0]) == "" {
		return schedule, invalid("Each service cron job requires an explicit command, http or workflow")
	}
	return schedule, validateCommands(model.ServiceCronProject(p, schedule))
}
