package cloudsdk

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
)

type CronStatus struct {
	Name, Status, Schedule, TimeZone, Revision string
}

type CronRun struct {
	ID, Status, Trigger, CreatedAt, ScheduledAt, FinishedAt string
}

// CronOperation identifies accepted work and the Job created by RunCronNow.
type CronOperation struct {
	OperationID string `json:"operationId"`
	RunID       string `json:"runId,omitempty"`
}

func (c *Client) CronStatus(ctx context.Context, name string) (CronStatus, error) {
	var status CronStatus
	err := c.readCron(ctx, &status, "status", name)
	return status, err
}

func (c *Client) CronHistory(ctx context.Context, name string) ([]CronRun, error) {
	var result struct{ Runs []CronRun }
	err := c.readCron(ctx, &result, "history", name)
	return result.Runs, err
}

// CronLogs reads the last tail lines of a specific run. A nil tail uses the controller default.
func (c *Client) CronLogs(ctx context.Context, name, runID string, tail *int) (string, error) {
	if _, err := cronLogsPath("", runID, tail); err != nil {
		return "", err
	}
	args := []string{runID}
	if tail != nil {
		args = append(args, "--tail", strconv.Itoa(*tail))
	}
	var result struct{ Text string }
	err := c.readCron(ctx, &result, "logs", name, args...)
	return result.Text, err
}

func (c *Client) PauseCron(ctx context.Context, name string) (CronOperation, error) {
	return c.cronMutation(ctx, "pause", name)
}

func (c *Client) ResumeCron(ctx context.Context, name string) (CronOperation, error) {
	return c.cronMutation(ctx, "resume", name)
}

func (c *Client) RunCronNow(ctx context.Context, name string) (CronOperation, error) {
	return c.cronMutation(ctx, "run-now", name)
}

func (c *Client) DeleteCron(ctx context.Context, name string) (CronOperation, error) {
	return c.cronMutation(ctx, "delete", name)
}

func (c *Client) readCron(ctx context.Context, output any, command, name string, args ...string) error {
	if _, err := cronPath(name); err != nil {
		return err
	}
	result, err := c.invoke(ctx, c.state, append(append([]string{"cron", command, name}, args...), "--json")...)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(result.Stdout), output)
}

func (c *Client) cronMutation(ctx context.Context, action, name string) (CronOperation, error) {
	var operation CronOperation
	if _, err := cronPath(name); err != nil {
		return operation, err
	}
	result, err := c.invoke(ctx, c.state, "cron", action, name, "--json")
	if err != nil {
		// A known accepted ID lets callers inspect uncertain operations without submitting again.
		_ = json.Unmarshal([]byte(result.Stdout), &operation)
		return operation, err
	}
	if err := json.Unmarshal([]byte(result.Stdout), &operation); err != nil {
		return operation, err
	}
	if operation.OperationID == "" || action == "run-now" && operation.RunID == "" {
		return operation, errors.New("controller returned an incomplete cron receipt")
	}
	return operation, nil
}

func cronPath(name string) (string, error) {
	app, job, attached := strings.Cut(name, "/")
	if !validCronName(app) || attached && !validCronName(job) {
		return "", errors.New("use a cron name or SERVICE/JOB")
	}
	path := "/v1/apps/" + app + "/cron"
	if attached {
		path += "/jobs/" + job
	}
	return path, nil
}

func validCronName(name string) bool {
	return appName.MatchString(name) && !strings.HasSuffix(name, "-")
}

var cronRunID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,61}[a-z0-9]$`)

func cronLogsPath(path, runID string, tail *int) (string, error) {
	if !cronRunID.MatchString(runID) {
		return "", errors.New("invalid Hostlier cron run ID")
	}
	path += "/runs/" + runID + "/logs"
	if tail != nil {
		if *tail < 0 || *tail > 10000 {
			return "", errors.New("cron log tail must be between 0 and 10000")
		}
		path += "?tail=" + strconv.Itoa(*tail)
	}
	return path, nil
}

func (a *apiRunner) cron(ctx context.Context, args []string) (Result, error) {
	if len(args) < 3 {
		return Result{}, errors.New("cron command requires a target")
	}
	path, err := cronPath(args[2])
	if err != nil {
		return Result{}, err
	}
	switch action := args[1]; action {
	case "status":
		return a.result(ctx, "GET", path, nil)
	case "history":
		return a.result(ctx, "GET", path+"/runs", nil)
	case "logs":
		if len(args) < 4 {
			return Result{}, errors.New("cron logs requires a run ID")
		}
		var tail *int
		if raw, ok := sdkArgument(args, "--tail"); ok {
			lines, err := strconv.Atoi(raw)
			if err != nil {
				return Result{}, errors.New("invalid cron log tail")
			}
			tail = &lines
		}
		route, err := cronLogsPath(path, args[3], tail)
		if err != nil {
			return Result{}, err
		}
		return a.result(ctx, "GET", route, nil)
	case "pause", "resume", "run-now", "delete":
		if action == "run-now" {
			action = "run"
		}
		var status CronStatus
		if err := a.request(ctx, "GET", path, nil, &status); err != nil {
			return Result{}, err
		}
		if status.Revision == "" {
			return Result{}, errors.New("controller returned no cron revision")
		}
		result, operation, err := a.approveOperation(ctx, "POST", path+"/action", map[string]string{"action": action, "revision": status.Revision})
		if err != nil || operation.RunID == "" {
			return result, err
		}
		var receipt CronOperation
		if err := json.Unmarshal([]byte(result.Stdout), &receipt); err != nil {
			return result, err
		}
		receipt.RunID = operation.RunID
		raw, err := json.Marshal(receipt)
		return Result{Stdout: string(raw), Stderr: result.Stderr}, err
	}
	return Result{}, errors.New("invalid Hostlier cron command")
}

func normalizeCronProject(project map[string]any) {
	normalize := func(schedule map[string]any) {
		if value, ok := schedule["schedule"].(string); ok {
			schedule["schedule"] = strings.TrimSpace(value)
			if schedule["timeZone"] == nil || schedule["timeZone"] == "" {
				schedule["timeZone"] = "Etc/UTC"
			}
			if args, ok := schedule["args"].([]any); ok && len(args) == 0 {
				delete(schedule, "args")
			}
		}
	}
	if project["kind"] == "cron" {
		normalize(project)
		if project["port"] == nil {
			project["port"] = 0
		}
		if env, ok := project["env"].(map[string]any); ok && len(env) == 0 {
			delete(project, "env")
		}
	}
	if jobs, ok := project["cron"].(map[string]any); ok {
		for _, value := range jobs {
			if schedule, ok := value.(map[string]any); ok {
				normalize(schedule)
			}
		}
	}
}
