package cli

import (
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"

	"hostlier/internal/model"
)

const functionHelpUsage = "function list [--all] [--server NAME] [--json]\n" +
	"function status NAME [--server NAME] [--json]\n" +
	"function invoke NAME [--data '{}' | --file payload.json] [--method POST] [--path /sub] [--server NAME] [--json]\n" +
	"function logs NAME [--tail N] [--follow] [--server NAME]\n" +
	"function delete NAME [--purge] [--server NAME]"

const functionHelpNote = "Deploy a kind: function manifest with hostlier plan and hostlier deploy.\n" +
	"Scaffold a new function manifest with hostlier init --kind function --runtime go|minion|container --entry PATH.\n" +
	"Use --server PROFILE and --on HOST to select the controller or fleet worker."

// functionCommand dispatches hostlier function list|status|invoke|logs|delete subcommands.
func (s *session) functionCommand() error {
	// Dispatch each supported FaaS lifecycle subcommand explicitly.
	switch s.sub {
	// List deployed kind: function workloads.
	case "list":
		return s.functionList()
	// Inspect status and runtime diagnostics for one function.
	case "status":
		return s.functionStatus()
	// Invoke a deployed function directly through the controller, waking if asleep.
	case "invoke":
		return s.functionInvoke()
	// Read or follow redacted function container logs.
	case "logs":
		return s.functionLogs()
	// Delete a deployed function workload.
	case "delete":
		return s.functionDelete()
	// Reject unrecognized function subcommands with a clear usage pointer.
	default:
		return model.Err("ARGUMENTS", "Unknown function command. See hostlier function --help")
	}
}

// supportsAllFlag allows --all on hostlier list, hostlier app list and hostlier function list.
func supportsAllFlag(args []string) bool {
	// Ordinary app listing uses top-level list.
	if len(args) > 0 && args[0] == "list" {
		return true
	}
	return len(args) >= 2 && args[0] == "function" && args[1] == "list"
}

// functionList prints deployed kind: function summaries from GET /v1/functions.
func (s *session) functionList() error {
	// Reject unexpected positional arguments on list.
	if len(s.parsed.args) != 2 {
		return model.Err("ARGUMENTS", "Usage: hostlier function list [--all]")
	}
	path := "/v1/functions"
	// Include deleted records only when explicitly requested via --all.
	if s.flags["all"] != "" {
		path += "?includeDeleted=true"
	}
	return s.getPrint(path)
}

// functionStatus prints status and runtime diagnostics for one named function.
func (s *session) functionStatus() error {
	name, err := s.functionNameArg("status")
	// Require exactly one function name positional.
	if err != nil {
		return err
	}
	return s.getPrint("/v1/apps/" + url.PathEscape(name))
}

// functionLogs reads or follows redacted logs for one named function.
func (s *session) functionLogs() error {
	name, err := s.functionNameArg("logs")
	// Require exactly one function name positional.
	if err != nil {
		return err
	}
	return s.followLogs("/v1/apps/" + url.PathEscape(name) + "/logs")
}

// functionDelete requests deletion of a deployed function workload.
func (s *session) functionDelete() error {
	name, err := s.functionNameArg("delete")
	// Require exactly one function name positional.
	if err != nil {
		return err
	}
	var result operationReceipt
	// Send the standard application delete lifecycle action with optional --purge.
	if err := s.request("POST", "/v1/apps/"+url.PathEscape(name)+"/action", map[string]any{
		"action": "delete",
		"purge":  s.flags["purge"] != "",
	}, &result); err != nil {
		return err
	}
	return s.observeAccepted(result)
}

// functionInvoke calls POST /v1/functions/{name}/invoke with optional --data or --file payload.
func (s *session) functionInvoke() error {
	name, err := s.functionNameArg("invoke")
	// Require exactly one function name positional.
	if err != nil {
		return err
	}
	payload, err := s.functionInvokePayload()
	// Reject conflicting or unreadable payload inputs before contacting the controller.
	if err != nil {
		return err
	}
	req := model.FunctionInvokeRequest{
		Method: defaultValue(strings.ToUpper(strings.TrimSpace(s.flags["method"])), "POST"),
		Path:   s.flags["path"],
		Body:   payload,
	}
	var resp model.FunctionInvokeResponse
	// Invoke the function through the authenticated controller API.
	if err := s.request("POST", "/v1/functions/"+url.PathEscape(name)+"/invoke", req, &resp); err != nil {
		return err
	}
	return s.print(resp)
}

// functionNameArg validates the single positional NAME argument for function subcommands.
func (s *session) functionNameArg(sub string) (string, error) {
	// Require exactly: hostlier function <sub> NAME.
	if len(s.parsed.args) != 3 || strings.TrimSpace(s.target) == "" {
		return "", model.Err("ARGUMENTS", fmt.Sprintf("Usage: hostlier function %s NAME", sub))
	}
	return s.target, nil
}

// functionInvokePayload reads an optional invocation body from --data or --file.
func (s *session) functionInvokePayload() (string, error) {
	dataVal, hasData := s.flags["data"]
	filePath, hasFile := s.flags["file"]
	// Reject ambiguous combinations of inline data and file payloads.
	if hasData && hasFile {
		return "", model.Err("ARGUMENTS", "Use either --data or --file, not both")
	}
	// Return inline payload directly when --data is supplied.
	if hasData {
		return dataVal, nil
	}
	// Read a bounded payload file when --file is supplied.
	if hasFile {
		return readBoundedInvokeFile(filePath)
	}
	return "", nil
}

// readBoundedInvokeFile reads at most 1 MiB from a local payload file.
func readBoundedInvokeFile(path string) (string, error) {
	file, err := os.Open(path)
	// Preserve filesystem errors when the payload file cannot be opened.
	if err != nil {
		return "", err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, (1<<20)+1))
	// Reject interrupted reads or payloads exceeding 1 MiB.
	if err != nil || len(raw) > (1<<20) {
		return "", model.Err("INPUT_LIMIT", "Payload file exceeds 1 MiB")
	}
	return string(raw), nil
}

// scaffoldInitFunction creates a declarative kind: function manifest for hostlier init --kind function.
func (s *session) scaffoldInitFunction(p model.Project) (model.Project, error) {
	p.Kind = model.FunctionKind
	src, err := s.scaffoldFunctionSource()
	// Require a valid function, image or container source before building the endpoint.
	if err != nil {
		return p, err
	}
	p.Source = src
	port, err := strconv.Atoi(defaultValue(s.flags["port"], "8080"))
	// Validate the listener port before writing the manifest.
	if err != nil || port < 1 || port > 65535 {
		return p, fmt.Errorf("Port must be between 1 and 65535")
	}
	p.Endpoint = &model.Endpoint{Exposure: "public", Port: port, Route: s.flags["route"], Protocol: "http"}
	p.IdleTimeout = defaultValue(s.flags["idle-timeout"], model.DefaultFunctionIdleTimeout)
	// Populate optional gateway auth, schedule and request timeout settings.
	if err := s.applyInitFunctionOptions(&p); err != nil {
		return p, err
	}
	return p, nil
}

// scaffoldFunctionSource selects source.function, source.image or source.container for function init.
func (s *session) scaffoldFunctionSource() (*model.Source, error) {
	// Allow standard registry image or container context when explicitly requested.
	if s.flags["image"] != "" || s.flags["context"] != "" {
		// Reject mixing --runtime/--entry with --image/--context.
		if s.flags["runtime"] != "" || s.flags["entry"] != "" {
			return nil, fmt.Errorf("Choose --runtime/--entry or --image/--context")
		}
		return s.scaffoldInitSource()
	}
	rt := defaultValue(strings.ToLower(strings.TrimSpace(s.flags["runtime"])), "go")
	entry := s.flags["entry"]
	// Provide sensible default entry paths for zero-Dockerfile Go and Minion functions.
	if entry == "" {
		entry = defaultFunctionEntry(rt)
	}
	return &model.Source{Function: &model.FunctionSource{
		Runtime:      rt,
		Entry:        entry,
		Architecture: s.flags["architecture"],
	}}, nil
}

// defaultFunctionEntry supplies starter entry paths when --entry is omitted during init.
func defaultFunctionEntry(rt string) string {
	// Pick a conventional entry file matching the chosen function runtime.
	switch rt {
	// Minion/TypeScript handlers default to ./handler.ts.
	case "minion":
		return "./handler.ts"
	// Go handlers default to ./cmd/handler.
	case "go":
		return "./cmd/handler"
	// Container runtime requires an explicit entry or --image.
	default:
		return ""
	}
}

// applyInitFunctionOptions attaches optional auth, schedule and timeout fields to a scaffolded function.
func (s *session) applyInitFunctionOptions(p *model.Project) error {
	// Attach gateway auth when any auth flag was supplied.
	if mode := s.flags["auth-mode"]; mode != "" || s.flags["auth-secret"] != "" || s.flags["auth-header"] != "" {
		p.Auth = &model.FunctionAuth{
			Mode:   defaultValue(mode, "bearer"),
			Secret: s.flags["auth-secret"],
			Header: s.flags["auth-header"],
		}
	}
	// Attach optional cron schedule and timezone.
	if sched := strings.TrimSpace(s.flags["schedule"]); sched != "" {
		p.Schedule = sched
		p.TimeZone = defaultValue(s.flags["time-zone"], "Etc/UTC")
	}
	timeout, err := s.parseCronTimeout(300)
	// Reject out-of-range or non-integer timeout flags.
	if err != nil {
		return err
	}
	// Persist only explicitly configured invocation timeouts.
	if timeout > 0 {
		p.TimeoutSeconds = timeout
	}
	return nil
}
