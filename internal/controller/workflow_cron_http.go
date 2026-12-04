package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"hostlier/internal/model"
	"hostlier/internal/workflowrun"
)

var secretPlaceholderRE = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// cronHTTPResult is the non-secret durable summary stored in workflow_steps and workflow_runs.
type cronHTTPResult struct {
	Method     string `json:"method"`
	URL        string `json:"url"`
	StatusCode int    `json:"statusCode,omitempty"`
	DurationMs int64  `json:"durationMs"`
	Error      string `json:"error,omitempty"`
}

// cronHTTPClient returns an SSRF-guarded HTTP client unless overridden in tests.
func (c *Controller) cronHTTPClient(timeout time.Duration) *http.Client {
	if c.opts.CronHTTPClient != nil {
		cloned := *c.opts.CronHTTPClient
		cloned.Timeout = timeout
		return &cloned
	}
	return &http.Client{
		Timeout:       timeout,
		Transport:     &http.Transport{Proxy: nil, DialContext: safeCronHTTPDial},
		CheckRedirect: checkCronHTTPRedirect,
	}
}

func safeCronHTTPDial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return nil, fmt.Errorf("resolve %s: %w", host, err)
	}
	for _, ip := range ips {
		if !publicRoutableIP(ip) {
			return nil, errors.New("HTTP cron target resolved to a non-public IP address")
		}
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	var lastErr error
	for _, ip := range ips {
		conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	return nil, lastErr
}

func checkCronHTTPRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return errors.New("too many redirects")
	}
	if (req.URL.Scheme != "https" && req.URL.Scheme != "http") || req.URL.User != nil {
		return errors.New("disallowed HTTP cron redirect target")
	}
	if len(via) > 0 {
		prev := via[len(via)-1].URL
		// Never downgrade an HTTPS cron target to plaintext HTTP across redirects.
		if prev.Scheme == "https" && req.URL.Scheme != "https" {
			return errors.New("disallowed HTTPS to HTTP cron redirect")
		}
		// Strip custom and credential headers when redirecting to a different origin.
		if !strings.EqualFold(prev.Scheme, req.URL.Scheme) || !strings.EqualFold(prev.Host, req.URL.Host) {
			for k := range req.Header {
				switch strings.ToLower(k) {
				case "accept", "accept-encoding", "content-type", "user-agent":
				default:
					req.Header.Del(k)
				}
			}
		}
	}
	return nil
}

var nonPublicIPPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "This host" / RFC 1122
	netip.MustParsePrefix("100.64.0.0/10"),   // Shared Address Space / CGNAT / Tailscale / Alibaba IMDS
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF Protocol Assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1
	netip.MustParsePrefix("198.18.0.0/15"),   // Benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3
	netip.MustParsePrefix("240.0.0.0/4"),     // Reserved / Broadcast
	netip.MustParsePrefix("100::/64"),        // IPv6 discard-only
	netip.MustParsePrefix("2001:db8::/32"),   // IPv6 documentation
}

// publicRoutableIP rejects loopback, RFC1918, CGNAT, link-local, metadata, multicast, reserved, and ULA addresses.
func publicRoutableIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, prefix := range nonPublicIPPrefixes {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

// startHTTPCronRun creates a durable workflow run for an HTTP cron tick and executes the request asynchronously.
func (c *Controller) startHTTPCronRun(schedule workflowrun.Schedule, owner, requestID string) (workflowrun.Run, error) {
	if schedule.HTTP == nil {
		return workflowrun.Run{}, errors.New("missing HTTP cron target")
	}
	sum := sha256.Sum256([]byte(owner + "\x00" + requestID))
	id := hex.EncodeToString(sum[:])
	if existing, err := c.store.GetWorkflowRun(id); err == nil {
		return existing, nil
	} else if !errors.Is(err, workflowrun.ErrNotFound) {
		return workflowrun.Run{}, err
	}
	inputData, _ := json.Marshal(map[string]any{
		"method": schedule.HTTP.Method,
		"url":    schedule.HTTP.URL,
	})
	now := c.opts.Now().UnixMilli()
	run := workflowrun.Run{
		Kind:        workflowrun.CronHTTPKind,
		Application: schedule.App,
		ID:          id,
		Owner:       owner,
		Name:        schedule.Target,
		Version:     "v1",
		Status:      "running",
		Steps:       1,
		Attempt:     1,
		CreatedAt:   now,
		UpdatedAt:   now,
		Request: workflowrun.Start{
			RequestID: requestID,
			Package:   "http",
			Input:     inputData,
			Timeout:   schedule.HTTP.TimeoutSeconds,
		},
	}
	step := &workflowrun.Step{
		Index:      0,
		ID:         "http-request",
		Name:       "http-request",
		Input:      inputData,
		ResumeSafe: false,
		Status:     "started",
		Attempt:    1,
	}
	if err := workflowrun.Commit(c.store, &run, step, workflowrun.Event{
		Kind: "accepted", Step: step.ID, Attempt: 1, Data: inputData,
	}); err != nil {
		return workflowrun.Run{}, err
	}
	c.wg.Add(1)
	go c.executeHTTPCronRun(run, *step, schedule)
	return run, nil
}

// executeHTTPCronRun resolves pinned secrets, performs the outbound HTTP request, and records the durable outcome.
func (c *Controller) executeHTTPCronRun(run workflowrun.Run, step workflowrun.Step, schedule workflowrun.Schedule) {
	defer c.wg.Done()
	timeout := time.Duration(schedule.HTTP.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(c.ctx, timeout)
	defer cancel()

	start := time.Now()
	result := cronHTTPResult{Method: schedule.HTTP.Method, URL: schedule.HTTP.URL}
	err := c.performCronHTTP(ctx, schedule, timeout, &result)
	result.DurationMs = time.Since(start).Milliseconds()

	if err != nil {
		result.Error = err.Error()
		step.Status = "failed"
		run.Status = "failed"
		run.Code = "HTTP_CRON_FAILED"
	} else {
		step.Status = "completed"
		run.Status = "succeeded"
		run.Code = ""
	}
	output, _ := json.Marshal(result)
	step.Output = output
	run.Result = output
	eventKind := "finished"
	if err != nil {
		eventKind = "failed"
	}
	_ = workflowrun.Commit(c.store, &run, &step, workflowrun.Event{
		Kind: eventKind, Step: step.ID, Attempt: step.Attempt, Data: output,
	})
}

func (c *Controller) performCronHTTP(ctx context.Context, schedule workflowrun.Schedule, timeout time.Duration, result *cronHTTPResult) error {
	secrets, err := c.resolveScheduleSecrets(schedule.SecretRefs)
	if err != nil {
		return err
	}
	var bodyReader io.Reader
	if schedule.HTTP.Body != "" {
		bodyReader = strings.NewReader(schedule.HTTP.Body)
	}
	req, err := http.NewRequestWithContext(ctx, schedule.HTTP.Method, schedule.HTTP.URL, bodyReader)
	if err != nil {
		return err
	}
	for k, v := range schedule.HTTP.Headers {
		expanded, err := expandHeaderSecrets(v, secrets)
		if err != nil {
			return err
		}
		req.Header.Set(k, expanded)
	}
	client := c.cronHTTPClient(timeout)
	if c.attachInternalAccess(req, schedule.App) {
		client = withoutInternalAccessOnRedirect(client)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8192))
	result.StatusCode = resp.StatusCode
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

func (c *Controller) resolveScheduleSecrets(refs map[string]workflowrun.ScheduleSecretRef) (map[string]string, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	converted := make(map[string]SecretRef, len(refs))
	for k, ref := range refs {
		converted[k] = SecretRef{Name: ref.Name, Revision: ref.Revision}
	}
	return c.operationSecrets(converted)
}

func expandHeaderSecrets(value string, secrets map[string]string) (string, error) {
	var missing string
	expanded := secretPlaceholderRE.ReplaceAllStringFunc(value, func(match string) string {
		key := match[2 : len(match)-1]
		if resolved, ok := secrets[key]; ok {
			return resolved
		}
		missing = key
		return match
	})
	if missing != "" {
		return "", fmt.Errorf("missing secret %s for HTTP cron header", missing)
	}
	return expanded, nil
}

// httpCronRunLogs formats the durable HTTP workflow step summary for `hostlier cron logs`.
func (c *Controller) httpCronRunLogs(target, runID string) (string, error) {
	run, err := c.store.GetWorkflowRun(runID)
	if err != nil || run.Name != target {
		return "", model.Err("NOT_FOUND", "Cron run not found")
	}
	if run.ExecutionKind() != workflowrun.CronHTTPKind {
		return "", model.Err("WORKFLOW_LOGS", "Workflow cron runs use durable history; run hostlier workflow status or workflow history for "+runID)
	}
	step, err := c.store.WorkflowStep(runID, 0)
	if err != nil || step == nil {
		return fmt.Sprintf("workflow %s status=%s\n", run.ID, run.Status), nil
	}
	var res cronHTTPResult
	if json.Unmarshal(step.Output, &res) != nil || res.Method == "" {
		return fmt.Sprintf("workflow %s status=%s\n", run.ID, run.Status), nil
	}
	if res.Error != "" {
		return fmt.Sprintf("HTTP %s %s -> error: %s (%dms)\n", res.Method, res.URL, res.Error, res.DurationMs), nil
	}
	return fmt.Sprintf("HTTP %s %s -> %d (%dms)\n", res.Method, res.URL, res.StatusCode, res.DurationMs), nil
}
