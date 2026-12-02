package cloudsdk

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strings"

	sdkproject "hostlier/packages/cloud-sdk-go/internal/project"
	"hostlier/packages/cloud-sdk-go/internal/transport"
)

// apiRunner adapts the shared signed gRPC transport to the core SDK Runner interfaces.
type apiRunner struct {
	api *transport.Client
}

func newAPIRunner(credentialFile string) (*apiRunner, error) {
	api, err := transport.New(credentialFile)
	if err != nil {
		return nil, err
	}
	return &apiRunner{api: api}, nil
}

func resultFromTransport(r transport.Result, err error) (Result, error) {
	return Result{Stdout: r.Stdout, Stderr: r.Stderr}, err
}

func (a *apiRunner) Run(ctx context.Context, args []string, _ string) (Result, error) {
	if len(args) == 0 {
		return Result{}, errors.New("missing Hostlier API action")
	}
	switch args[0] {
	case "validate":
		path, ok := sdkArgument(args, "--file")
		if !ok {
			return Result{}, errors.New("project file is required")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return Result{}, err
		}
		if _, err := sdkproject.Parse(data); err != nil {
			return Result{}, err
		}
		return Result{Stdout: `{"valid":true}`}, nil
	case "deploy", "update":
		path, ok := sdkArgument(args, "--file")
		if !ok {
			return Result{}, errors.New("project file is required")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return Result{}, err
		}
		spec, err := sdkproject.Parse(data)
		if err != nil {
			return Result{}, err
		}
		if err := sdkproject.LowerStoredReferences(spec, args[0] == "update"); err != nil {
			return Result{}, &transport.PlanRejectedError{Err: err}
		}
		return resultFromTransport(a.api.PlanAndApply(ctx, spec, ""))
	case "scale":
		if len(args) < 2 || !appName.MatchString(args[1]) {
			return Result{}, errors.New("invalid application name")
		}
		var app struct {
			Spec map[string]any `json:"spec"`
		}
		if err := a.api.Request(ctx, "GET", "/v1/apps/"+url.PathEscape(args[1]), nil, &app); err != nil {
			return Result{}, err
		}
		if app.Spec == nil {
			return Result{}, errors.New("controller returned no application specification")
		}
		cpu, cpuOK := sdkArgument(args, "--cpu")
		memory, memoryOK := sdkArgument(args, "--memory")
		if !cpuOK || !memoryOK {
			return Result{}, errors.New("CPU and memory are required")
		}
		limits, _ := app.Spec["resources"].(map[string]any)
		if limits == nil {
			limits = map[string]any{}
		}
		limits["cpu"], limits["memory"] = cpu, memory
		app.Spec["resources"] = limits
		delete(app.Spec, "autoscaling")
		delete(app.Spec, "sleepAfter")
		return resultFromTransport(a.api.PlanAndApply(ctx, app.Spec, "scale"))
	case "status":
		path := "/v1/status"
		if len(args) > 1 && args[1] != "--json" {
			path = "/v1/apps/" + url.PathEscape(args[1])
		}
		return resultFromTransport(a.api.Result(ctx, "GET", path, nil))
	case "domains":
		return resultFromTransport(a.api.Result(ctx, "GET", "/v1/domains", nil))
	case "operation":
		if len(args) < 2 || args[1] == "" {
			return Result{}, errors.New("operation ID is required")
		}
		return resultFromTransport(a.api.Result(ctx, "GET", "/v1/operations/"+url.PathEscape(args[1]), nil))
	case "start", "stop", "delete":
		if len(args) < 2 || !appName.MatchString(args[1]) || strings.HasSuffix(args[1], "-") {
			return Result{}, errors.New("invalid application name")
		}
		purge := false
		for i := 2; i < len(args); i++ {
			switch args[i] {
			case "--purge":
				if args[0] != "delete" {
					return Result{}, errors.New("only delete supports purge")
				}
				purge = true
			case "--server":
				if i+1 >= len(args) {
					return Result{}, errors.New("server is required")
				}
				i++
			default:
				return Result{}, errors.New("unsupported lifecycle argument")
			}
		}
		return resultFromTransport(a.api.ApproveAndWait(ctx, "POST", "/v1/apps/"+url.PathEscape(args[1])+"/action", map[string]any{"action": args[0], "purge": purge}))
	case "secret":
		if len(args) >= 3 && args[1] == "delete" && appName.MatchString(args[2]) {
			return resultFromTransport(a.api.Approve(ctx, "DELETE", "/v1/secrets/"+url.PathEscape(args[2]), map[string]any{}))
		}
	}
	return Result{}, errors.New("unsupported Hostlier SDK API action")
}

func (a *apiRunner) RunInput(ctx context.Context, args []string, _ string, input []byte) (Result, error) {
	if len(args) < 4 || args[0] != "secret" || args[1] != "set" || !appName.MatchString(args[2]) || args[3] != "--stdin" || len(input) == 0 || len(input) > 65536 {
		return Result{}, errors.New("invalid secret API request")
	}
	body := map[string]any{"value": string(input), "requestId": transport.RequestID()}
	if app, ok := sdkArgument(args, "--app"); ok {
		if !appName.MatchString(app) {
			return Result{}, errors.New("invalid owning application name")
		}
		body["owner"] = app
	}
	return resultFromTransport(a.api.Approve(ctx, "PUT", "/v1/secrets/"+url.PathEscape(args[2]), body))
}

// Same wire intent is used on retries; neither request IDs nor approval IDs are regenerated.
func (a *apiRunner) SubmitJob(ctx context.Context, body json.RawMessage) (Job, error) {
	var job Job
	err := a.api.Request(ctx, "POST", "/v1/provisioning", body, &job)
	return job, err
}

func (a *apiRunner) GetJob(ctx context.Context, id string) (Job, error) {
	var job Job
	err := a.api.Request(ctx, "GET", "/v1/provisioning/"+id, nil, &job)
	return job, err
}

// WatchJob observes durable provisioning receipts through native gRPC. A dropped
// stream reattaches to the same actor-owned job without another submission.
func (a *apiRunner) WatchJob(ctx context.Context, id string, observe func(Job) error) error {
	return a.api.WatchReceipt(ctx, "/v1/provisioning/"+id, func(raw json.RawMessage, changed bool) (bool, error) {
		var job Job
		if json.Unmarshal(raw, &job) != nil {
			return false, errors.New("invalid provisioning watch event")
		}
		if err := validateJob(job, id); err != nil {
			return false, err
		}
		if changed {
			if err := observe(job); err != nil {
				return false, err
			}
		}
		return job.Terminal(), nil
	})
}

func sdkArgument(args []string, flag string) (string, bool) {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1], args[i+1] != ""
		}
	}
	return "", false
}

// compile-time guards keep the direct adapter compatible with the SDK state machine.
var _ Runner = (*apiRunner)(nil)
var _ InputRunner = (*apiRunner)(nil)
var _ JobRunner = (*apiRunner)(nil)
