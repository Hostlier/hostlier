package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"

	"hostlier/internal/config"
	"hostlier/internal/model"
	"hostlier/internal/workflowrun"
)

type controllerInfraExecutor struct {
	c *Controller
}

// ExecuteInfraOp runs a reusable Hostlier infrastructure operation on behalf of a workflow run.
// It enforces BOTH the run's explicitly approved InfraScope (default-deny when absent) AND
// the run owner's live controller & swarm permissions without exposing credentials to the pod.
func (x *controllerInfraExecutor) ExecuteInfraOp(ctx context.Context, run workflowrun.Run, op, target string, params map[string]any) (json.RawMessage, error) {
	if !workflowrun.InfraScopeAllows(run.Request.Infra, op, target) {
		return nil, model.Err("SCOPE_DENIED", "Workflow run is not approved for this infrastructure operation or target")
	}
	owner := run.Owner
	switch op {
	case "app-status":
		return x.appStatus(owner, target)
	case "resource-status":
		return x.resourceStatus(owner, target)
	case "backup-database":
		return x.backupDatabase(ctx, owner, target)
	case "backup-app-database":
		dep, _ := params["dependency"].(string)
		return x.backupAppDatabase(ctx, owner, target, dep)
	case "backup-volume":
		vol, _ := params["volume"].(string)
		dest, _ := params["destination"].(string)
		return x.backupVolume(ctx, owner, target, vol, dest)
	case "restore-volume":
		vol, _ := params["volume"].(string)
		backupID, _ := params["backupId"].(string)
		return x.restoreVolume(ctx, owner, target, vol, backupID)
	case "app-action":
		action, _ := params["action"].(string)
		return x.appAction(ctx, owner, target, action)
	case "scale-app":
		replicasFloat, ok := params["replicas"].(float64)
		if !ok || replicasFloat < 0 || replicasFloat > 100 || float64(int(replicasFloat)) != replicasFloat {
			return nil, model.Err("INVALID_REQUEST", "scale-app requires an integer replica count between 0 and 100")
		}
		return x.scaleApp(ctx, owner, target, int(replicasFloat))
	default:
		return nil, model.Err("UNSUPPORTED_OPERATION", "Unsupported workflow infrastructure operation")
	}
}

func (x *controllerInfraExecutor) appStatus(owner, appName string) (json.RawMessage, error) {
	c := x.c
	c.mu.Lock()
	defer c.mu.Unlock()
	app := c.state.Applications[appName]
	if app == nil {
		return nil, model.Err("NOT_FOUND", "Application not found")
	}
	swarmID := c.appSwarmID(appName)
	if !c.swarmAppVisible(owner, swarmID, appName) {
		return nil, model.Err("SCOPE_DENIED", "Workflow owner cannot read this application")
	}
	return json.Marshal(map[string]any{
		"name":     app.Name,
		"status":   app.Status,
		"swarm":    c.swarmDisplayName(swarmID),
		"replicas": model.DesiredReplicas(app.Spec),
		"url":      app.URL,
	})
}

func (x *controllerInfraExecutor) resourceStatus(owner, resName string) (json.RawMessage, error) {
	c := x.c
	c.mu.Lock()
	defer c.mu.Unlock()
	res := c.state.Resources[resName]
	if res == nil {
		return nil, model.Err("NOT_FOUND", "Resource not found")
	}
	if !c.unrestrictedSwarmActor(owner) {
		if res.OwnerApplication == "" || !c.swarmAppVisible(owner, c.appSwarmID(res.OwnerApplication), res.OwnerApplication) {
			return nil, model.Err("SCOPE_DENIED", "Workflow owner cannot read this resource")
		}
	}
	return json.Marshal(map[string]any{
		"name":             res.Name,
		"type":             res.Type,
		"status":           res.Status,
		"storage":          res.Spec.Storage,
		"ownerApplication": res.OwnerApplication,
	})
}

func (x *controllerInfraExecutor) backupDatabase(ctx context.Context, owner, resName string) (json.RawMessage, error) {
	c := x.c
	c.mu.Lock()
	res := c.state.Resources[resName]
	if res == nil {
		c.mu.Unlock()
		return nil, model.Err("NOT_FOUND", "Resource not found")
	}
	if !c.unrestrictedSwarmActor(owner) {
		if res.OwnerApplication == "" || !c.actorHasServiceBackupGrant(owner, res.OwnerApplication) {
			c.mu.Unlock()
			return nil, model.Err("SCOPE_DENIED", "Workflow owner cannot back up this database")
		}
	}
	req, _ := http.NewRequestWithContext(ctx, "POST", "/v1/resources/"+resName+"/backups", strings.NewReader(""))
	out, err := c.createBackup(req, res)
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

func (x *controllerInfraExecutor) backupAppDatabase(ctx context.Context, owner, appName, dep string) (json.RawMessage, error) {
	c := x.c
	c.mu.Lock()
	app := c.state.Applications[appName]
	if app == nil {
		c.mu.Unlock()
		return nil, model.Err("NOT_FOUND", "Application not found")
	}
	if !c.actorHasServiceBackupGrant(owner, app.Name) {
		c.mu.Unlock()
		return nil, model.Err("SCOPE_DENIED", "Workflow owner lacks service backup permission for this application")
	}
	var body string
	if dep != "" {
		raw, _ := json.Marshal(map[string]string{"dependency": dep})
		body = string(raw)
	}
	req, _ := http.NewRequestWithContext(ctx, "POST", "/v1/apps/"+appName+"/backups", strings.NewReader(body))
	out, err := c.triggerAppBackup(req, app)
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

func (x *controllerInfraExecutor) backupVolume(ctx context.Context, owner, appName, volName, destID string) (json.RawMessage, error) {
	c := x.c
	c.mu.Lock()
	app := c.state.Applications[appName]
	if app == nil {
		c.mu.Unlock()
		return nil, model.Err("NOT_FOUND", "Application not found")
	}
	if !c.actorHasServiceBackupGrant(owner, app.Name) {
		c.mu.Unlock()
		return nil, model.Err("SCOPE_DENIED", "Workflow owner lacks volume backup permission for this application")
	}
	if _, ok := app.Spec.Volumes[volName]; !ok {
		c.mu.Unlock()
		return nil, model.Err("NOT_FOUND", "Volume not found on application")
	}
	destFP := ""
	if destID != "" {
		d := c.opts.RecoveryDestinations[destID]
		if d == nil {
			c.mu.Unlock()
			return nil, model.Err("RECOVERY_DESTINATION", "Configured destination not found")
		}
		destFP = d.Fingerprint()
	}
	id := random()
	swarmID := c.appSwarmID(app.Name)
	createdAt := c.opts.Now().UnixMilli()
	c.mu.Unlock()

	c.execMu.Lock()
	rec, err := c.executeVolumeBackup(ctx, id, app.Name, volName, swarmID, "", destID, destFP, createdAt)
	c.execMu.Unlock()
	if err != nil {
		return nil, err
	}
	return json.Marshal(rec)
}

func (x *controllerInfraExecutor) restoreVolume(ctx context.Context, owner, appName, volName, backupID string) (json.RawMessage, error) {
	c := x.c
	c.mu.Lock()
	app := c.state.Applications[appName]
	if app == nil {
		c.mu.Unlock()
		return nil, model.Err("NOT_FOUND", "Application not found")
	}
	if !c.actorHasServiceBackupGrant(owner, app.Name) {
		c.mu.Unlock()
		return nil, model.Err("SCOPE_DENIED", "Workflow owner lacks volume restore permission for this application")
	}
	if app.Status != "stopped" && model.DesiredReplicas(app.Spec) > 0 {
		c.mu.Unlock()
		return nil, model.Err("APP_BUSY", "Stop the application before restoring its volume")
	}
	if _, ok := app.Spec.Volumes[volName]; !ok {
		c.mu.Unlock()
		return nil, model.Err("NOT_FOUND", "Declared volume not found on application")
	}
	vb, ok := c.state.VolumeBackups[backupID]
	if !ok || vb.Application != app.Name || vb.Volume != volName {
		c.mu.Unlock()
		return nil, model.Err("NOT_FOUND", "Volume backup not found for this application and volume")
	}
	mgr, ok := c.opts.Runtime.(model.VolumeBackupManager)
	if !ok {
		c.mu.Unlock()
		return nil, model.Err("UNSUPPORTED_OPERATION", "Volume restore unavailable on this runtime")
	}
	targetApp := app.Name
	if err := c.reserveVolumeRestoreLocked(targetApp); err != nil {
		c.mu.Unlock()
		return nil, err
	}
	blobName := vb.ID + ".volbackup"
	resolvedID := vb.ID
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		c.releaseVolumeRestoreLocked(targetApp)
		c.mu.Unlock()
	}()

	// Decrypt outside c.mu so large volume restores do not stall controller RPCs.
	spool, spoolPath, cleanup, err := c.newBackupSpoolFile("wf-vol-restore-*.tar")
	if err != nil {
		return nil, err
	}
	defer cleanup()
	size, decErr := c.store.DecryptBlobToWriter(blobName, spool)
	if decErr == nil {
		decErr = spool.Sync()
	}
	closeErr := spool.Close()
	if decErr != nil || closeErr != nil {
		return nil, model.Err("BACKUP_UNAVAILABLE", "Volume backup could not be decrypted")
	}

	c.execMu.Lock()
	c.mu.Lock()
	currentApp := c.state.Applications[targetApp]
	var verifyErr error
	if currentApp == nil || currentApp.Status == "deleted" {
		verifyErr = model.Err("NOT_FOUND", "Application no longer exists")
	} else if _, hasVol := currentApp.Spec.Volumes[volName]; !hasVol {
		verifyErr = model.Err("NOT_FOUND", "Declared volume no longer exists on application")
	} else if currentApp.Status != "stopped" && model.DesiredReplicas(currentApp.Spec) > 0 {
		verifyErr = model.Err("APP_BUSY", "Application is no longer stopped; aborting volume restore")
	}
	c.mu.Unlock()

	var restoreErr error
	if verifyErr != nil {
		restoreErr = verifyErr
	} else {
		src, openErr := os.Open(spoolPath)
		if openErr != nil {
			restoreErr = openErr
		} else {
			restoreErr = mgr.RestoreVolumeFrom(ctx, targetApp, volName, src, size)
			src.Close()
		}
	}
	c.execMu.Unlock()
	if restoreErr != nil {
		return nil, restoreErr
	}
	return json.Marshal(map[string]any{"restored": true, "application": targetApp, "volume": volName, "backupId": resolvedID, "bytes": size})
}

func (x *controllerInfraExecutor) actorHasAppAction(owner, appName, perm string) bool {
	c := x.c
	if c.unrestrictedSwarmActor(owner) {
		return true
	}
	swarmID := c.appSwarmID(appName)
	for _, g := range c.state.Authorizations {
		if g.Device != owner || g.Host != "local" || !c.authorizationLive(g) {
			continue
		}
		if g.Scope == "all" {
			return true
		}
		if g.Scope == "actions" && containsName(g.Actions, perm) && grantSwarmApp(g, swarmID, appName) {
			return true
		}
	}
	return false
}

func (c *Controller) waitForOperation(ctx context.Context, opID string) (*Operation, error) {
	for {
		c.mu.Lock()
		op := c.state.Operations[opID]
		if op == nil {
			c.mu.Unlock()
			return nil, model.Err("NOT_FOUND", "Operation not found")
		}
		if op.Status == "succeeded" || op.Status == "failed" || op.Status == "interrupted" || op.Status == "superseded" {
			snapshot := *op
			c.mu.Unlock()
			if snapshot.Status != "succeeded" {
				if snapshot.Error != nil {
					return &snapshot, snapshot.Error
				}
				return &snapshot, model.Err("RUNTIME_FAILED", "Operation did not succeed")
			}
			return &snapshot, nil
		}
		if c.jobChange == nil {
			c.jobChange = make(chan struct{})
		}
		ch := c.jobChange
		c.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.ctx.Done():
			return nil, c.ctx.Err()
		}
	}
}

func (x *controllerInfraExecutor) appAction(ctx context.Context, owner, appName, action string) (json.RawMessage, error) {
	permMap := map[string]string{
		"start":   model.AppsStart,
		"stop":    model.AppsStop,
		"restart": model.AppsRestart,
	}
	perm, ok := permMap[action]
	if !ok {
		return nil, model.Err("INVALID_ACTION", "Workflow app-action supports start, stop, or restart")
	}
	c := x.c
	c.mu.Lock()
	app := c.state.Applications[appName]
	if app == nil || app.Status == "deleted" {
		c.mu.Unlock()
		return nil, model.Err("NOT_FOUND", "Application not found")
	}
	if !x.actorHasAppAction(owner, appName, perm) {
		c.mu.Unlock()
		return nil, model.Err("SCOPE_DENIED", "Workflow owner lacks "+perm+" permission")
	}
	receipt, err := c.queueAppAction(app, action, false, owner)
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	opID := receipt.(map[string]string)["operationId"]
	if _, err := c.waitForOperation(ctx, opID); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"target": appName, "action": action, "status": actionStatus(action), "operationId": opID})
}

func (x *controllerInfraExecutor) scaleApp(ctx context.Context, owner, appName string, replicas int) (json.RawMessage, error) {
	c := x.c
	c.mu.Lock()
	app := c.state.Applications[appName]
	if app == nil || app.Status == "deleted" {
		c.mu.Unlock()
		return nil, model.Err("NOT_FOUND", "Application not found")
	}
	if app.Spec.Kind == model.CronKind || app.Spec.Kind == model.WorkflowKind || app.Spec.Kind == "memory" {
		c.mu.Unlock()
		return nil, model.Err("INVALID_ACTION", "Application kind does not support replica scaling")
	}
	if !x.actorHasAppAction(owner, appName, model.AppsScale) || (replicas == 0 && !x.actorHasAppAction(owner, appName, model.AppsStop)) {
		c.mu.Unlock()
		return nil, model.Err("SCOPE_DENIED", "Workflow owner lacks scaling permission")
	}
	if c.busy(app.Name) {
		c.mu.Unlock()
		return nil, model.Err("APP_BUSY", "Application has active operation")
	}
	spec := app.Spec
	r := replicas
	spec.Replicas = &r
	spec.SleepAfter = ""
	spec.Autoscaling = nil
	spec, err := config.ValidateProject(spec)
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if err := c.validateDeploymentRuntime(spec); err != nil {
		c.mu.Unlock()
		return nil, err
	}
	spec, secretRefs, err := c.scaleSpecification(spec)
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	deps, err := c.prepareDependencies(ctx, spec)
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	workflowPlans, err := c.prepareWorkflow(ctx, spec)
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	app = c.state.Applications[appName]
	if app == nil || app.Status == "deleted" {
		c.mu.Unlock()
		return nil, model.Err("NOT_FOUND", "Application not found")
	}
	if c.busy(app.Name) {
		c.mu.Unlock()
		return nil, model.Err("APP_BUSY", "Application has active operation")
	}
	op := &Operation{
		SwarmID:       c.appSwarmID(app.Name),
		Workflow:      workflowPlans,
		Dependencies:  deps,
		ID:            random(),
		Kind:          "deploy",
		Name:          app.Name,
		Spec:          spec,
		SecretRefs:    secretRefs,
		Status:        "queued",
		Actor:         owner,
		MemorySources: app.MemorySources,
	}
	receipt, err := c.acceptOperation(op)
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	opID := receipt.(map[string]string)["operationId"]
	if _, err := c.waitForOperation(ctx, opID); err != nil {
		return nil, err
	}
	status := "running"
	if replicas == 0 {
		status = "stopped"
	}
	return json.Marshal(map[string]any{"target": appName, "action": fmt.Sprintf("scale:%d", replicas), "status": status, "operationId": opID})
}
