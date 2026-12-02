package cli

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"hostlier/internal/config"
	"hostlier/internal/model"
)

// scaffoldInitProject builds only the selected workload's authored fields.
func (s *session) scaffoldInitProject(root, kind string) (model.Project, error) {
	name := initName(filepath.Base(root))
	// A separate member has its own identity, independent of the containing project directory.
	if kind == "sidecar" {
		name = "sidecar"
	}
	p := model.Project{Version: 2, Name: defaultValue(s.flags["name"], name)}
	// Exports have no container lifecycle or source settings.
	if kind == "memory" {
		return s.scaffoldInitMemory(p)
	}
	// Standalone cron omits all service and endpoint fields.
	if kind == "cron" {
		return s.scaffoldStandaloneCronProject(p)
	}
	// Stateless FaaS functions scaffold source.function, idleTimeout and optional auth/schedule.
	if kind == "function" {
		return s.scaffoldInitFunction(p)
	}
	var err error
	// Container workloads need an explicit source without source-code discovery.
	if p.Source, err = s.scaffoldInitSource(); err != nil {
		return p, err
	}
	// The primary application reserves this member identity.
	if kind == "sidecar" && p.Name == "app" {
		return p, fmt.Errorf("Sidecar name app is reserved for the primary application; choose --name NAME")
	}
	return s.scaffoldInitService(p, kind == "sidecar")
}

func (s *session) scaffoldStandaloneCronProject(p model.Project) (model.Project, error) {
	schedule, err := s.scaffoldInitCron()
	if err != nil {
		return p, err
	}
	p.Kind, p.Schedule, p.TimeZone = model.CronKind, schedule.Schedule, schedule.TimeZone
	if schedule.HTTP != nil || schedule.Workflow != nil {
		if s.hasContainerSourceFlags() {
			return p, fmt.Errorf("HTTP and workflow cron init do not accept --image, --context or --architecture")
		}
		p.HTTP = schedule.HTTP
		if schedule.Workflow != nil {
			p.Source = &model.Source{Workflow: schedule.Workflow}
		}
		return p, nil
	}
	if p.Source, err = s.scaffoldInitSource(); err != nil {
		return p, err
	}
	p.Command, p.Args = schedule.Command, schedule.Args
	return p, nil
}

func (s *session) hasContainerSourceFlags() bool {
	return s.flags["image"] != "" || s.flags["context"] != "" || s.flags["architecture"] != ""
}

// scaffoldInitMemory declares server paths without inspecting the laptop filesystem.
func (s *session) scaffoldInitMemory(p model.Project) (model.Project, error) {
	// An export's identity and host path must be deliberate.
	if s.flags["export"] == "" || s.flags["path"] == "" {
		return p, fmt.Errorf("Memory init requires --export NAME and --path /absolute/server/path")
	}
	protocols := strings.Split(defaultValue(s.flags["protocols"], "webdav"), ",")
	// Whitespace around comma-separated protocol names has no semantic meaning.
	for i := range protocols {
		protocols[i] = strings.TrimSpace(protocols[i])
	}
	p.Version, p.Kind = 3, "memory"
	p.Exports = map[string]model.MemoryExport{s.flags["export"]: {Path: s.flags["path"], Protocols: protocols, ReadOnly: s.flags["read-only"] == "true"}}
	return p, nil
}

// scaffoldInitService applies commands and readiness without inventing an executable probe.
func (s *session) scaffoldInitService(p model.Project, sidecar bool) (model.Project, error) {
	var err error
	// Commands retain argv boundaries and are never executed during init.
	if p.Command, err = s.initArgv("command", false); err != nil {
		return p, err
	}
	// Arguments are independent from an image's default entry point.
	if p.Args, err = s.initArgv("args", false); err != nil {
		return p, err
	}
	p.Workload = defaultValue(s.flags["workload"], "service")
	// Endpoint shape must match the selected lifecycle.
	if p.Endpoint, err = s.scaffoldInitEndpoint(p.Workload, sidecar); err != nil {
		return p, err
	}
	probe, err := s.initArgv("health-exec", sidecar)
	// Public services can keep their usual HTTP readiness defaults.
	if len(probe) > 0 {
		p.Health = &model.Health{Exec: probe}
	}
	return p, err
}

// scaffoldInitEndpoint makes sidecars local to their parent and workers listener-free.
func (s *session) scaffoldInitEndpoint(workload string, sidecar bool) (*model.Endpoint, error) {
	// Worker declarations must not silently discard an explicit port.
	if workload == "worker" {
		// A worker cannot accept traffic in the shared namespace.
		if _, present := s.flags["port"]; present {
			return nil, fmt.Errorf("Worker sidecars do not accept --port")
		}
		return &model.Endpoint{Exposure: "none"}, nil
	}
	// Guessing a sidecar port could collide with its parent or siblings.
	if sidecar && s.flags["port"] == "" {
		return nil, fmt.Errorf("Service sidecars require --port PORT distinct from the app and other sidecars")
	}
	port, err := strconv.Atoi(defaultValue(s.flags["port"], "8080"))
	// Validate the user's decimal port before creating an endpoint.
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("Port must be between 1 and 65535")
	}
	endpoint := &model.Endpoint{Exposure: "public", Port: port, Route: s.flags["route"]}
	// Only the independent parent receives public exposure.
	if sidecar {
		endpoint.Exposure = "loopback"
	}
	return endpoint, nil
}

// scaffoldInitSource selects an inert registry reference or a local build declaration.
func (s *session) scaffoldInitSource() (*model.Source, error) {
	// Registry syntax can be checked without fetching the image.
	if image := s.flags["image"]; image != "" {
		// Image references name registry content, not transport URLs.
		if strings.Contains(image, "://") {
			return nil, fmt.Errorf("--image requires a registry image reference without a URL scheme")
		}
		// Invalid registry coordinates must not become a generated deployment.
		if err := config.ValidateRegistryImage(image, ""); err != nil {
			return nil, err
		}
		return &model.Source{Image: image}, nil
	}
	// Relative contexts retain their meaning beside the generated manifest.
	if context := s.flags["context"]; context != "" {
		return &model.Source{Container: &model.ContainerSource{Context: context, Architecture: defaultValue(s.flags["architecture"], "amd64")}}, nil
	}
	return nil, fmt.Errorf("Workload init requires --image IMAGE or --context DIR; use --detect for app discovery")
}

// scaffoldInitCron shares the schedule and argv/workflow/HTTP contract between standalone and attached jobs.
func (s *session) scaffoldInitCron() (model.CronSchedule, error) {
	job := model.CronSchedule{Schedule: strings.TrimSpace(s.flags["schedule"]), TimeZone: defaultValue(s.flags["time-zone"], "Etc/UTC")}
	// Scheduling must be explicit before a runnable job is proposed.
	if job.Schedule == "" {
		return job, fmt.Errorf("Cron init requires --schedule '0 7 * * *'")
	}
	if strings.TrimSpace(s.flags["http-url"]) != "" {
		return s.scaffoldHTTPCron(job)
	}
	if strings.TrimSpace(s.flags["workflow"]) != "" {
		return s.scaffoldWorkflowCron(job)
	}
	return s.scaffoldContainerCron(job)
}

func (s *session) scaffoldHTTPCron(job model.CronSchedule) (model.CronSchedule, error) {
	if s.flags["workflow"] != "" || s.flags["command"] != "" || s.flags["args"] != "" {
		return job, fmt.Errorf("Cron init cannot combine --http-url with --workflow, --command or --args")
	}
	h := &model.CronHTTP{
		Method: defaultValue(strings.ToUpper(strings.TrimSpace(s.flags["http-method"])), "GET"),
		URL:    strings.TrimSpace(s.flags["http-url"]),
		Body:   s.flags["http-body"],
	}
	timeout, err := s.parseCronTimeout(300)
	if err != nil {
		return job, err
	}
	h.TimeoutSeconds = timeout
	job.HTTP = h
	return job, nil
}

func (s *session) scaffoldWorkflowCron(job model.CronSchedule) (model.CronSchedule, error) {
	if s.flags["command"] != "" || s.flags["args"] != "" || s.flags["http-method"] != "" || s.flags["http-body"] != "" {
		return job, fmt.Errorf("Cron init cannot combine --workflow with container or HTTP options")
	}
	wf := &model.CronWorkflow{Package: strings.TrimSpace(s.flags["workflow"])}
	if rawInput, ok := s.flags["workflow-input"]; ok {
		var decoded any
		if err := json.Unmarshal([]byte(rawInput), &decoded); err != nil {
			return job, fmt.Errorf("--workflow-input must be valid JSON")
		}
		wf.Input = decoded
	}
	timeout, err := s.parseCronTimeout(86400)
	if err != nil {
		return job, err
	}
	wf.TimeoutSeconds = timeout
	job.Workflow = wf
	return job, nil
}

func (s *session) scaffoldContainerCron(job model.CronSchedule) (model.CronSchedule, error) {
	for _, flag := range []string{"http-method", "http-body", "workflow-input", "timeout"} {
		if _, ok := s.flags[flag]; ok {
			return job, fmt.Errorf("--%s requires --http-url or --workflow", flag)
		}
	}
	var err error
	if job.Command, err = s.initArgv("command", true); err != nil {
		return job, err
	}
	job.Args, err = s.initArgv("args", false)
	return job, err
}

func (s *session) parseCronTimeout(maxSeconds int) (int, error) {
	raw, ok := s.flags["timeout"]
	if !ok {
		return 0, nil
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds < 1 || seconds > maxSeconds {
		return 0, fmt.Errorf("--timeout must be an integer between 1 and %d seconds", maxSeconds)
	}
	return seconds, nil
}

// initArgv accepts literal JSON vectors without shell splitting or execution.
func (s *session) initArgv(flag string, required bool) ([]string, error) {
	value, supplied := s.flags[flag]
	// An omitted optional vector preserves the image's default command or arguments.
	if !supplied && !required {
		return nil, nil
	}
	var values []any
	message := fmt.Errorf("--%s requires a JSON array of strings, such as '[\"/app/run\",\"argument\"]'", flag)
	// Decode as untyped values so JSON null elements cannot silently become empty strings.
	if json.Unmarshal([]byte(value), &values) != nil || values == nil {
		return nil, message
	}
	argv := make([]string, len(values))
	// Every element must be a literal string, including empty ordinary arguments.
	for i, value := range values {
		var ok bool
		// Reject numeric, object and null elements without echoing their contents.
		if argv[i], ok = value.(string); !ok {
			return nil, message
		}
	}
	// Executable vectors require argv zero; plain argument lists may be empty.
	if flag != "args" && (len(argv) == 0 || strings.TrimSpace(argv[0]) == "") {
		return nil, message
	}
	return argv, nil
}
