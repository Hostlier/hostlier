package model

import (
	"context"
	"strings"
)

const (
	// FunctionKind identifies an externally triggered stateless FaaS workload.
	FunctionKind = "function"
	// FunctionAuthSecretKey namespaces gateway auth secrets outside container env vars.
	FunctionAuthSecretKey = "auth/function"
	// DefaultFunctionIdleTimeout is the default scale-to-zero window for kind: function.
	DefaultFunctionIdleTimeout = "5m"
	// DefaultFunctionPort is the default container HTTP listener port for kind: function.
	DefaultFunctionPort = 8080
	// DefaultFunctionTimeoutSeconds bounds default HTTP and scheduled function invocations.
	DefaultFunctionTimeoutSeconds = 30
	// DefaultFunctionHMACHeader is the default signature header verified in hmac auth mode.
	DefaultFunctionHMACHeader = "X-Hostlier-Signature-256"
)

// FunctionSource selects a zero-Dockerfile Go, Minion/TypeScript or container function runtime.
type FunctionSource struct {
	Runtime      string `json:"runtime" yaml:"runtime"`
	Entry        string `json:"entry,omitempty" yaml:"entry,omitempty"`
	Architecture string `json:"architecture,omitempty" yaml:"architecture,omitempty"`
}

// FunctionAuth configures gateway-level authentication enforced before waking a sleeping function.
type FunctionAuth struct {
	Mode   string `json:"mode" yaml:"mode"`
	Secret string `json:"secret,omitempty" yaml:"secret,omitempty"`
	Header string `json:"header,omitempty" yaml:"header,omitempty"`
}

// FunctionInvokeRequest represents an explicit controller-proxied function invocation.
type FunctionInvokeRequest struct {
	Method  string            `json:"method,omitempty"`
	Path    string            `json:"path,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body,omitempty"`
}

// FunctionInvokeResponse carries the bounded HTTP reply from an invoked function.
type FunctionInvokeResponse struct {
	Status     int               `json:"status"`
	Headers    map[string]string `json:"headers,omitempty"`
	Body       string            `json:"body,omitempty"`
	DurationMs int64             `json:"durationMs"`
}

// FunctionRuntime wakes and invokes a deployed function directly over its private runtime upstream.
type FunctionRuntime interface {
	// InvokeFunction wakes a sleeping function if necessary and returns its bounded HTTP response.
	InvokeFunction(context.Context, string, FunctionInvokeRequest) (FunctionInvokeResponse, error)
}

// IsFunction reports whether a project declares a kind: function workload.
func IsFunction(p Project) bool {
	return p.Kind == FunctionKind
}

// FunctionAuthEnabled reports whether gateway authentication is enforced for a project.
func FunctionAuthEnabled(p Project) bool {
	return p.Auth != nil && p.Auth.Mode != "" && p.Auth.Mode != "public"
}

// FunctionAuthSecretName strips an optional secret:// prefix from an auth secret reference.
func FunctionAuthSecretName(auth *FunctionAuth) string {
	// Missing auth configuration references no secret.
	if auth == nil || auth.Secret == "" {
		return ""
	}
	return strings.TrimPrefix(strings.TrimSpace(auth.Secret), "secret://")
}
