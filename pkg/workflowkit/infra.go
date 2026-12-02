package workflowkit

import (
	"encoding/json"
	"errors"
)

// InfraRequest encodes a controller-executed reusable infrastructure operation.
type InfraRequest struct {
	Target string         `json:"target"`
	Params map[string]any `json:"params,omitempty"`
}

// BackupReceipt summarizes a durable database backup created by a workflow infra operation.
type BackupReceipt struct {
	BackupID         string `json:"backupId"`
	Name             string `json:"name"`
	Type             string `json:"type"`
	Size             int64  `json:"size"`
	OwnerApplication string `json:"ownerApplication,omitempty"`
}

// VolumeBackupReceipt summarizes a durable encrypted application volume backup.
type VolumeBackupReceipt struct {
	ID          string `json:"id"`
	Application string `json:"application"`
	Volume      string `json:"volume"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
	Destination string `json:"destination,omitempty"`
}

// VolumeRestoreReceipt confirms an application volume restore executed by the controller.
type VolumeRestoreReceipt struct {
	Restored    bool   `json:"restored"`
	Application string `json:"application"`
	Volume      string `json:"volume"`
	BackupID    string `json:"backupId"`
	Bytes       int64  `json:"bytes"`
}

// AppStatusReceipt returns safe non-secret application status to a workflow.
type AppStatusReceipt struct {
	Name     string `json:"name"`
	Status   string `json:"status"`
	Swarm    string `json:"swarm,omitempty"`
	Replicas int    `json:"replicas"`
	URL      string `json:"url,omitempty"`
}

// ResourceStatusReceipt returns safe non-secret database resource status to a workflow.
type ResourceStatusReceipt struct {
	Name             string `json:"name"`
	Type             string `json:"type"`
	Status           string `json:"status"`
	Storage          string `json:"storage"`
	OwnerApplication string `json:"ownerApplication,omitempty"`
}

// ActionReceipt records a completed controller lifecycle operation.
type ActionReceipt struct {
	Target      string `json:"target"`
	Action      string `json:"action"`
	Status      string `json:"status"`
	OperationID string `json:"operationId,omitempty"`
}

// RunInfraOp invokes a named controller-owned infrastructure operation deterministically.
// On pod restart/replay, a previously completed step replays its committed receipt from
// the encrypted workflow journal without re-executing the external mutation.
func RunInfraOp[Out any](ctx *Context, id, operation, target string, params map[string]any) (Out, error) {
	var zero Out
	if !portableName.MatchString(id) || !portableName.MatchString(operation) || target == "" {
		return zero, errors.New("infra operation requires a portable step ID, operation name, and target")
	}
	payload, err := json.Marshal(InfraRequest{Target: target, Params: params})
	if err != nil {
		return zero, err
	}
	reply, err := ctx.exchange(Message{Kind: "infra-op", ID: id, Name: operation, Data: payload})
	if err != nil {
		return zero, err
	}
	if reply.Action != "replay" && reply.Action != "completed" {
		return zero, errors.New("unexpected workflow infra-op reply")
	}
	var out Out
	if len(reply.Data) > 0 && json.Unmarshal(reply.Data, &out) != nil {
		return zero, errors.New("invalid workflow infra-op output")
	}
	return out, nil
}

// BackupDatabase triggers an encrypted native backup of a managed database resource.
func BackupDatabase(ctx *Context, stepID, resourceName string) (BackupReceipt, error) {
	return RunInfraOp[BackupReceipt](ctx, stepID, "backup-database", resourceName, nil)
}

// BackupAppDatabase triggers a service-isolated encrypted backup of an application's owned database.
func BackupAppDatabase(ctx *Context, stepID, appName, dependency string) (BackupReceipt, error) {
	params := map[string]any{}
	if dependency != "" {
		params["dependency"] = dependency
	}
	return RunInfraOp[BackupReceipt](ctx, stepID, "backup-app-database", appName, params)
}

// BackupVolume triggers an encrypted backup of an application's persistent volume.
func BackupVolume(ctx *Context, stepID, appName, volumeName, destination string) (VolumeBackupReceipt, error) {
	params := map[string]any{"volume": volumeName}
	if destination != "" {
		params["destination"] = destination
	}
	return RunInfraOp[VolumeBackupReceipt](ctx, stepID, "backup-volume", appName, params)
}

// RestoreVolume restores a verified encrypted volume backup into a stopped application's volume.
func RestoreVolume(ctx *Context, stepID, appName, volumeName, backupID string) (VolumeRestoreReceipt, error) {
	return RunInfraOp[VolumeRestoreReceipt](ctx, stepID, "restore-volume", appName, map[string]any{
		"volume":   volumeName,
		"backupId": backupID,
	})
}

// AppStatus reads safe non-secret status metadata for an application.
func AppStatus(ctx *Context, stepID, appName string) (AppStatusReceipt, error) {
	return RunInfraOp[AppStatusReceipt](ctx, stepID, "app-status", appName, nil)
}

// ResourceStatus reads safe non-secret status metadata for a managed database resource.
func ResourceStatus(ctx *Context, stepID, resourceName string) (ResourceStatusReceipt, error) {
	return RunInfraOp[ResourceStatusReceipt](ctx, stepID, "resource-status", resourceName, nil)
}

// AppAction runs a bounded application lifecycle action ("start", "stop", or "restart").
func AppAction(ctx *Context, stepID, appName, action string) (ActionReceipt, error) {
	return RunInfraOp[ActionReceipt](ctx, stepID, "app-action", appName, map[string]any{"action": action})
}

// ScaleApp updates an application's desired replica count through the controller.
func ScaleApp(ctx *Context, stepID, appName string, replicas int) (ActionReceipt, error) {
	return RunInfraOp[ActionReceipt](ctx, stepID, "scale-app", appName, map[string]any{"replicas": replicas})
}
