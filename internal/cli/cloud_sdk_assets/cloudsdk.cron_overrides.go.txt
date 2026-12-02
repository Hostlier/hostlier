package cron

import (
	"encoding/json"
	"errors"
	"strings"

	sdkproject "hostlier/packages/cloud-sdk-go/internal/project"
)

// HTTP configures an outbound HTTP/API request executed as a durable workflow on a schedule.
type HTTP struct {
	Method         string            `json:"method,omitempty"`
	URL            string            `json:"url"`
	Headers        map[string]string `json:"headers,omitempty"`
	Body           string            `json:"body,omitempty"`
	TimeoutSeconds int               `json:"timeoutSeconds,omitempty"`
}

// Workflow configures an installed Go workflow package as a cron job's executable target.
type Workflow struct {
	Package        string `json:"package"`
	Digest         string `json:"digest,omitempty"`
	Input          any    `json:"input,omitempty"`
	TimeoutSeconds int    `json:"timeoutSeconds,omitempty"`
}

type capturedWorkflow struct {
	pkg            string
	digest         string
	timeoutSeconds int
	encodedInput   []byte
	inputErr       error
}

// Override applies cron target overrides when passed in cloudsdk.CreateOptions.Extensions.
type Override struct {
	apply func(map[string]any) error
}

// ApplyHostlierExtension implements cloudsdk.CreateExtension.
func (o Override) ApplyHostlierExtension(doc *sdkproject.Document) error {
	if o.apply == nil || doc == nil {
		return nil
	}
	return o.apply(doc.Spec)
}

func captureWorkflow(w Workflow) capturedWorkflow {
	input := w.Input
	if input == nil {
		input = map[string]any{}
	}
	encoded, err := json.Marshal(input)
	return capturedWorkflow{
		pkg:            w.Package,
		digest:         w.Digest,
		timeoutSeconds: w.TimeoutSeconds,
		encodedInput:   encoded,
		inputErr:       err,
	}
}

func cloneHTTP(h HTTP) HTTP {
	out := h
	if h.Headers != nil {
		out.Headers = make(map[string]string, len(h.Headers))
		for k, v := range h.Headers {
			out.Headers[k] = v
		}
	}
	return out
}

// WithWorkflow sets or overrides the workflow target of a standalone kind: cron bundle.
func WithWorkflow(target Workflow) Override {
	captured := captureWorkflow(target)
	return Override{apply: func(spec map[string]any) error {
		return setCronWorkflows(spec, &captured, nil)
	}}
}

// WithWorkflows sets or overrides workflow targets for named jobs under a service's cron map.
func WithWorkflows(targets map[string]Workflow) Override {
	copied := make(map[string]capturedWorkflow, len(targets))
	for k, v := range targets {
		copied[k] = captureWorkflow(v)
	}
	return Override{apply: func(spec map[string]any) error {
		return setCronWorkflows(spec, nil, copied)
	}}
}

// WithHTTP sets or overrides the HTTP target of a standalone kind: cron bundle.
func WithHTTP(target HTTP) Override {
	copied := cloneHTTP(target)
	return Override{apply: func(spec map[string]any) error {
		return setCronHTTPs(spec, &copied, nil)
	}}
}

// WithHTTPs sets or overrides HTTP targets for named jobs under a service's cron map.
func WithHTTPs(targets map[string]HTTP) Override {
	copied := make(map[string]HTTP, len(targets))
	for k, v := range targets {
		copied[k] = cloneHTTP(v)
	}
	return Override{apply: func(spec map[string]any) error {
		return setCronHTTPs(spec, nil, copied)
	}}
}

func cronWorkflowMap(w capturedWorkflow) (map[string]any, error) {
	pkg := strings.TrimSpace(w.pkg)
	if !validCronName(pkg) {
		return nil, errors.New("invalid Hostlier workflow package name")
	}
	digest := strings.TrimSpace(w.digest)
	if digest != "" && !sdkproject.WorkflowDigestPattern.MatchString(digest) {
		return nil, errors.New("invalid Hostlier workflow digest")
	}
	if w.timeoutSeconds < 0 || w.timeoutSeconds > 86400 {
		return nil, errors.New("workflow timeoutSeconds must be between 1 and 86400")
	}
	if w.inputErr != nil || len(w.encodedInput) >= 64*1024 {
		return nil, errors.New("workflow input must be JSON smaller than 64 KiB")
	}
	var canonical any
	if err := json.Unmarshal(w.encodedInput, &canonical); err != nil {
		return nil, errors.New("workflow input must be valid JSON")
	}
	entry := map[string]any{"package": pkg, "input": canonical}
	if digest != "" {
		entry["digest"] = digest
	}
	if w.timeoutSeconds > 0 {
		entry["timeoutSeconds"] = w.timeoutSeconds
	}
	return entry, nil
}

func cronHTTPMap(h HTTP) (map[string]any, error) {
	url := strings.TrimSpace(h.URL)
	if url == "" || (!strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "http://")) {
		return nil, errors.New("HTTP cron url must start with http:// or https://")
	}
	method := strings.ToUpper(strings.TrimSpace(h.Method))
	if method == "" {
		method = "GET"
	}
	switch method {
	case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD":
	default:
		return nil, errors.New("invalid HTTP cron method")
	}
	if h.TimeoutSeconds < 0 || h.TimeoutSeconds > 300 {
		return nil, errors.New("HTTP cron timeoutSeconds must be between 1 and 300")
	}
	entry := map[string]any{"method": method, "url": url}
	if len(h.Headers) > 0 {
		headers := make(map[string]any, len(h.Headers))
		for k, v := range h.Headers {
			headers[k] = v
		}
		entry["headers"] = headers
	}
	if h.Body != "" {
		entry["body"] = h.Body
	}
	if h.TimeoutSeconds > 0 {
		entry["timeoutSeconds"] = h.TimeoutSeconds
	}
	return entry, nil
}

func setCronHTTPs(spec map[string]any, standalone *HTTP, attached map[string]HTTP) error {
	if standalone != nil {
		if spec["kind"] != "cron" {
			return errors.New("cron.WithHTTP requires a kind: cron bundle")
		}
		entry, err := cronHTTPMap(*standalone)
		if err != nil {
			return err
		}
		spec["http"] = entry
		delete(spec, "source")
		delete(spec, "image")
		delete(spec, "command")
		delete(spec, "args")
	}
	if len(attached) > 0 {
		if spec["kind"] == "cron" {
			return errors.New("cron.WithHTTPs applies to service-attached cron jobs, not standalone crons")
		}
		jobs, _ := spec["cron"].(map[string]any)
		for name, target := range attached {
			if !validCronName(name) || jobs == nil {
				return errors.New("cron.WithHTTPs references an unknown service cron job")
			}
			schedule, ok := jobs[name].(map[string]any)
			if !ok {
				return errors.New("cron.WithHTTPs references an unknown service cron job")
			}
			entry, err := cronHTTPMap(target)
			if err != nil {
				return err
			}
			schedule["http"] = entry
			delete(schedule, "workflow")
			delete(schedule, "command")
			delete(schedule, "args")
		}
	}
	return nil
}

func setCronWorkflows(spec map[string]any, standalone *capturedWorkflow, attached map[string]capturedWorkflow) error {
	if standalone != nil {
		if spec["kind"] != "cron" {
			return errors.New("cron.WithWorkflow requires a kind: cron bundle")
		}
		entry, err := cronWorkflowMap(*standalone)
		if err != nil {
			return err
		}
		spec["source"] = map[string]any{"workflow": entry}
		delete(spec, "http")
		delete(spec, "image")
		delete(spec, "command")
		delete(spec, "args")
	}
	if len(attached) > 0 {
		if spec["kind"] == "cron" {
			return errors.New("cron.WithWorkflows applies to service-attached cron jobs, not standalone crons")
		}
		jobs, _ := spec["cron"].(map[string]any)
		for name, workflow := range attached {
			if !validCronName(name) || jobs == nil {
				return errors.New("cron.WithWorkflows references an unknown service cron job")
			}
			schedule, ok := jobs[name].(map[string]any)
			if !ok {
				return errors.New("cron.WithWorkflows references an unknown service cron job")
			}
			entry, err := cronWorkflowMap(workflow)
			if err != nil {
				return err
			}
			schedule["workflow"] = entry
			delete(schedule, "http")
			delete(schedule, "command")
			delete(schedule, "args")
		}
	}
	return nil
}
