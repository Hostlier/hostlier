package memory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	sdkproject "hostlier/packages/cloud-sdk-go/internal/project"
	"hostlier/packages/cloud-sdk-go/internal/transport"
)

// Export configures one host directory exported over WebDAV and/or S3.
type Export struct {
	Path      string   `json:"path"`
	Protocols []string `json:"protocols"`
	ReadOnly  bool     `json:"readOnly,omitempty"`
}

// Project describes a version 3 kind: memory .hostlier document.
type Project struct {
	Version int               `json:"version"`
	Kind    string            `json:"kind"`
	Name    string            `json:"name"`
	Exports map[string]Export `json:"exports"`
}

// ReadProject validates a version 3 .hostlier file without contacting its host.
func ReadProject(file string) (Project, error) {
	var project Project
	raw, err := os.ReadFile(file)
	if err != nil {
		return project, err
	}
	spec, err := sdkproject.Parse(raw)
	if err != nil {
		return project, err
	}
	data, err := json.Marshal(spec)
	if err != nil {
		return project, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&project); err != nil {
		return project, err
	}
	return project, ValidateProject(project)
}

// ValidateProject verifies that project is a well-formed version 3 memory manifest.
func ValidateProject(project Project) error {
	if project.Version != 3 || project.Kind != "memory" || !sdkproject.AppName.MatchString(project.Name) || len(project.Exports) < 1 || len(project.Exports) > 32 {
		return errors.New("memory projects require version 3, kind memory, a name and 1 to 32 exports")
	}
	for name, export := range project.Exports {
		if !sdkproject.AppName.MatchString(name) || len(export.Path) > 4096 || !path.IsAbs(export.Path) || export.Path == "/" || path.Clean(export.Path) != export.Path || strings.ContainsAny(export.Path, "\\\x00\r\n") {
			return errors.New("memory exports require a name and a canonical absolute host path other than /")
		}
		if len(export.Protocols) == 0 || len(export.Protocols) > 2 {
			return errors.New("select webdav and/or s3 for each export")
		}
		seen := map[string]bool{}
		for _, protocol := range export.Protocols {
			if seen[protocol] || protocol != "webdav" && protocol != "s3" {
				return errors.New("memory export protocols must be unique: webdav and/or s3")
			}
			seen[protocol] = true
		}
	}
	return nil
}

// ControllerOptions selects a signed remote device or an owner-only local socket.
// ControllerURL supplies the public HTTPS origin for local grant files and mounts.
type ControllerOptions struct {
	CredentialFile string
	SocketPath     string
	ControllerURL  string
}

// Controller manages deployments, lifecycle, grants, and mounts on a memory controller.
type Controller struct {
	api    *transport.Client
	origin string
}

// OpenController connects to a remote signed memory controller or local Unix socket.
func OpenController(ctx context.Context, options ControllerOptions) (*Controller, error) {
	var api *transport.Client
	var origin string
	var err error
	if options.SocketPath == "" {
		api, err = transport.New(options.CredentialFile)
		if err != nil {
			return nil, err
		}
		origin = api.Origin()
	} else {
		if options.CredentialFile != "" || !filepath.IsAbs(options.SocketPath) {
			return nil, errors.New("use an absolute controller socket path or a credential file")
		}
		api, err = transport.NewSocket(options.SocketPath)
		if err != nil {
			return nil, err
		}
	}
	success := false
	defer func() {
		if !success {
			api.Close()
		}
	}()
	if options.ControllerURL != "" {
		public, err := memoryOrigin(options.ControllerURL)
		if err != nil {
			return nil, err
		}
		public.Path = ""
		if origin != "" && origin != public.String() {
			return nil, errors.New("memory credential belongs to another controller")
		}
		origin = public.String()
	}
	var status struct{ Mode string }
	if err := api.Request(ctx, "GET", "/v1/memory", nil, &status); err != nil {
		return nil, err
	}
	if status.Mode != "memory" {
		return nil, errors.New("this SDK client requires a memory controller")
	}
	success = true
	return &Controller{api: api, origin: origin}, nil
}

// Close releases idle connections held by the controller client.
func (c *Controller) Close() {
	if c != nil && c.api != nil {
		c.api.Close()
	}
}

// Plan is a reviewed deployment plan for a memory project.
type Plan struct {
	ID          string          `json:"id"`
	Fingerprint string          `json:"fingerprint"`
	ExpiresAt   int64           `json:"expiresAt"`
	Spec        Project         `json:"spec"`
	Changes     json.RawMessage `json:"changes"`
}

// Deployment describes a persisted memory deployment on the controller.
type Deployment struct {
	Name     string  `json:"name"`
	Status   string  `json:"status"`
	Revision string  `json:"revision"`
	Spec     Project `json:"spec"`
}

// Operation summarizes a memory controller deployment or lifecycle operation.
type Operation struct {
	ID     string          `json:"id"`
	Name   string          `json:"name"`
	Kind   string          `json:"kind"`
	Action string          `json:"action,omitempty"`
	Status string          `json:"status"`
	Error  json.RawMessage `json:"error,omitempty"`
}

var memoryReceiptID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func (c *Controller) Plan(ctx context.Context, project Project) (Plan, error) {
	var plan Plan
	if err := ValidateProject(project); err != nil {
		return plan, err
	}
	err := c.api.Request(ctx, "POST", "/v1/plans", map[string]Project{"spec": project}, &plan)
	return plan, err
}

func (c *Controller) Apply(ctx context.Context, plan Plan) (Operation, error) {
	if !memoryReceiptID.MatchString(plan.ID) || plan.Fingerprint == "" || plan.Spec.Kind != "memory" {
		return Operation{}, errors.New("expected a reviewed memory plan")
	}
	request := sha256.Sum256([]byte("memory-apply:" + plan.ID))
	return c.change(ctx, "/v1/plans/"+plan.ID+"/apply", map[string]any{"approved": true, "fingerprint": plan.Fingerprint, "requestId": hex.EncodeToString(request[:16])})
}

func (c *Controller) Deploy(ctx context.Context, project Project) (Operation, error) {
	plan, err := c.Plan(ctx, project)
	if err != nil {
		return Operation{}, err
	}
	return c.Apply(ctx, plan)
}

func (c *Controller) List(ctx context.Context) ([]Deployment, error) {
	var response struct{ Applications []Deployment }
	err := c.api.Request(ctx, "GET", "/v1/apps", nil, &response)
	if err == nil {
		for _, app := range response.Applications {
			if app.Spec.Kind != "memory" {
				return nil, errors.New("Hostlier returned an invalid memory inventory")
			}
		}
	}
	return response.Applications, err
}

func (c *Controller) Status(ctx context.Context, name string) (Deployment, error) {
	var app Deployment
	if !sdkproject.AppName.MatchString(name) {
		return app, errors.New("invalid Hostlier memory deployment name")
	}
	err := c.api.Request(ctx, "GET", "/v1/apps/"+name, nil, &app)
	if err == nil && (app.Name != name || app.Spec.Kind != "memory") {
		return app, errors.New("Hostlier returned an invalid memory deployment")
	}
	return app, err
}

func (c *Controller) Operation(ctx context.Context, id string) (Operation, error) {
	var op Operation
	if !memoryReceiptID.MatchString(id) {
		return op, errors.New("invalid Hostlier operation ID")
	}
	err := c.api.Request(ctx, "GET", "/v1/operations/"+id, nil, &op)
	return op, err
}

func (c *Controller) Start(ctx context.Context, name string) (Operation, error) {
	return c.lifecycle(ctx, name, "start")
}

func (c *Controller) Stop(ctx context.Context, name string) (Operation, error) {
	return c.lifecycle(ctx, name, "stop")
}

func (c *Controller) Restart(ctx context.Context, name string) (Operation, error) {
	return c.lifecycle(ctx, name, "restart")
}

func (c *Controller) Delete(ctx context.Context, name string) (Operation, error) {
	return c.lifecycle(ctx, name, "delete")
}

func (c *Controller) lifecycle(ctx context.Context, name, action string) (Operation, error) {
	if _, err := c.Status(ctx, name); err != nil {
		return Operation{}, err
	}
	return c.change(ctx, "/v1/apps/"+name+"/action", map[string]string{"action": action})
}

func (c *Controller) change(ctx context.Context, path string, body any) (Operation, error) {
	receipt, result, err := c.api.ApproveOperation(ctx, "POST", path, body)
	var accepted struct{ OperationID string }
	_ = json.Unmarshal([]byte(receipt.Stdout), &accepted)
	return Operation{ID: accepted.OperationID, Status: result.Status, Name: result.Name, Kind: result.Kind, Action: result.Action}, err
}

// Grant describes an issued memory export grant without exposing its credentials.
type Grant struct {
	ID        string `json:"id"`
	Export    string `json:"export"`
	Revision  string `json:"revision"`
	ReadOnly  bool   `json:"readOnly"`
	Revoked   bool   `json:"revoked"`
	ExpiresAt int64  `json:"expiresAt"`
}

// GrantOptions configures a newly issued memory export grant file.
type GrantOptions struct {
	Output   string
	Duration time.Duration // Zero uses 24 hours.
	Writable bool          // Request write access explicitly.
}

// GrantReceipt reports the created grant metadata and saved credential path.
type GrantReceipt struct {
	ID              string
	CredentialsFile string
	ReadOnly        bool
	ExpiresAt       int64
}

func (c *Controller) Grants(ctx context.Context, name string) ([]Grant, error) {
	var result struct{ Grants []Grant }
	if !sdkproject.AppName.MatchString(name) {
		return nil, errors.New("invalid Hostlier memory deployment name")
	}
	err := c.api.Request(ctx, "GET", "/v1/memory/"+name+"/grants", nil, &result)
	return result.Grants, err
}

func (c *Controller) Grant(ctx context.Context, name, export string, options GrantOptions) (GrantReceipt, error) {
	var receipt GrantReceipt
	duration := options.Duration
	if duration == 0 {
		duration = 24 * time.Hour
	}
	if !sdkproject.AppName.MatchString(name) || !sdkproject.AppName.MatchString(export) || options.Output == "" || duration < time.Minute || duration > 30*24*time.Hour {
		return receipt, errors.New("grant requires a deployment, export, output file and a duration of 1 minute to 30 days")
	}
	output, err := filepath.Abs(options.Output)
	if err != nil {
		return receipt, err
	}
	file, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return receipt, err
	}
	saved := false
	defer func() {
		_ = file.Close()
		if !saved {
			_ = os.Remove(output)
		}
	}()
	result, err := c.api.Approve(ctx, "POST", "/v1/memory/"+name+"/grants", map[string]any{
		"export": export, "readOnly": !options.Writable, "durationSeconds": int64(duration / time.Second),
	})
	if err != nil {
		return receipt, err
	}
	var grant struct {
		AccessKeyID, Password, SecretAccessKey string
		ReadOnly                               bool
		ExpiresAt                              int64
	}
	if err := json.Unmarshal([]byte(result.Stdout), &grant); err != nil || !memoryReceiptID.MatchString(grant.AccessKeyID) || grant.Password == "" || grant.SecretAccessKey == "" {
		return receipt, errors.New("Hostlier returned an incomplete memory grant")
	}
	receipt = GrantReceipt{ID: grant.AccessKeyID, ReadOnly: grant.ReadOnly, ExpiresAt: grant.ExpiresAt}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal([]byte(result.Stdout), &payload); err != nil {
		return receipt, err
	}
	if c.origin != "" {
		payload["controller"], _ = json.Marshal(c.origin)
	}
	if err := json.NewEncoder(file).Encode(payload); err != nil {
		return receipt, err
	}
	if err := file.Sync(); err != nil {
		return receipt, err
	}
	if err := file.Close(); err != nil {
		return receipt, err
	}
	saved = true
	receipt.CredentialsFile = output
	return receipt, nil
}

func (c *Controller) Revoke(ctx context.Context, name, id string) error {
	if !sdkproject.AppName.MatchString(name) || !memoryReceiptID.MatchString(id) {
		return errors.New("invalid memory deployment name or grant ID")
	}
	_, err := c.api.Approve(ctx, "DELETE", "/v1/memory/"+name+"/grants/"+id, map[string]any{})
	return err
}

// Mount invokes the platform WebDAV client with the process terminal for authentication.
func (c *Controller) Mount(ctx context.Context, name, export, directory string) error {
	if c.origin == "" || !sdkproject.AppName.MatchString(export) || directory == "" {
		return errors.New("native mounting requires a controller HTTPS origin, export and mountpoint")
	}
	app, err := c.Status(ctx, name)
	if err != nil {
		return err
	}
	webdav := false
	for _, protocol := range app.Spec.Exports[export].Protocols {
		webdav = webdav || protocol == "webdav"
	}
	if !webdav {
		return errors.New("this memory export does not enable WebDAV")
	}
	mountpoint, err := filepath.Abs(directory)
	if err != nil {
		return err
	}
	info, err := os.Lstat(mountpoint)
	if err != nil || !info.IsDir() {
		return errors.New("mountpoint must be an existing empty directory")
	}
	entries, err := os.ReadDir(mountpoint)
	if err != nil || len(entries) != 0 {
		return errors.New("mountpoint must be an existing empty directory")
	}
	address := c.origin + "/memory/webdav/" + name + "/" + export + "/"
	var command *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		command = exec.CommandContext(ctx, "/sbin/mount_webdav", "-i", "-s", address, mountpoint)
	case "linux":
		command = exec.CommandContext(ctx, "mount", "-t", "davfs", address, mountpoint)
	default:
		return errors.New("native mounting requires macOS or Linux")
	}
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := command.Run(); err != nil {
		return fmt.Errorf("native WebDAV mount failed: %w", err)
	}
	return nil
}
