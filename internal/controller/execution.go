package controller

import (
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"hostlier/internal/model"
	"hostlier/pkg/workflow"
)

var safeCode = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
var safeDiagnosticStage = regexp.MustCompile(`^[a-z][a-z0-9/-]{0,119}$`)

// enqueue keeps accepted operations alive independently of the requesting CLI.
func (c *Controller) enqueue(id string) {
	c.wg.Add(1)
	go c.runOperation(id)
}

// runOperation serializes runtime changes and package cleanup without holding the state lock during external work.
func (c *Controller) runOperation(id string) {
	defer c.wg.Done()
	c.execMu.Lock()
	defer c.execMu.Unlock()
	c.mu.Lock()
	op := c.state.Operations[id]
	// Release the state lock when shutdown or persistence prevents execution.
	if !c.beginOperation(op) {
		c.mu.Unlock()
		return
	}
	input := c.operationInput(op)
	c.mu.Unlock()
	result := c.executeOperation(input)
	// Release tenant connections first. A failed runtime purge never authorizes a database drop.
	if result.err == nil && len(input.postgresPurges) != 0 {
		result.err = c.purgePostgresSteps(op.Name, input.postgresPurges)
	}
	c.mu.Lock()
	// Retire the receipts in the same terminal save as the app, only after every drop succeeded.
	if result.err == nil {
		// Leave unrelated workflow ownership and provider secrets intact.
		for _, task := range input.postgresPurges {
			delete(c.state.WorkflowRecords, task.request.Key)
		}
	}
	defer c.mu.Unlock()
	c.finishOperation(op, result)
}

// beginOperation durably records execution before any runtime side effects occur.
// The caller holds the state lock.
func (c *Controller) beginOperation(op *Operation) bool {
	// Do not begin new runtime work after shutdown starts.
	if c.closed {
		return false
	}
	op.Status = "running"
	c.log("Operation started", op.ID, "info")
	// Mark the operation failed when running state cannot be durably recorded.
	if err := c.saveOperationWorkflow(op, "attempt-started"); err != nil {
		op.Status = "failed"
		op.Error = &model.Error{Code: "STATE_WRITE_FAILED", Message: "Unable to persist execution state"}
		return false
	}
	return true
}

// operationInput snapshots prior deployment and decrypts exactly the approved secret revisions.
// The caller holds the state lock; accepted operation specifications are immutable.
func (c *Controller) operationInput(op *Operation) operationInput {
	input := operationInput{operation: op, serviceCrons: len(op.Spec.Cron) != 0 || (op.Spec.Kind == model.FunctionKind && op.Spec.Schedule != "") || c.hasServiceCrons(op.Name)}
	input.secrets, input.err = c.operationSecrets(op.SecretRefs)
	// Snapshot the existing deployment for runtime replacement and lifecycle work.
	if app := c.state.Applications[op.Name]; app != nil {
		previous := app.Deployment
		input.previous = &previous
		// A previous purge may already have removed compute and some database objects.
		input.resumePurge = c.postgresPurgePending(app)
		// SDK SubmitPurge and approved permanent app deletes share this path. Retain and stop never resolve admin credentials.
		if input.err == nil && op.Kind == "action" && op.Action == "delete" && op.Purge {
			input.postgresPurges, input.err = c.postgresPurges(app)
			// Never redeploy or restart with partially deleted credentials.
		} else if input.resumePurge && (op.Kind == "deploy" || op.Kind == "action") {
			input.err = model.Err("WORKFLOW_CONFLICT", "Finish the pending PostgreSQL purge first")
		}
	}
	return input
}

// operationSecrets fails closed if an accepted secret revision is unavailable.
func (c *Controller) operationSecrets(refs map[string]SecretRef) (map[string]string, error) {
	secrets := map[string]string{}
	// Inspect all pinned references before changing protected deployment inputs.
	for env, ref := range refs {
		secret := c.state.Secrets[ref.Name]
		// Reject this path: Secret unavailable.
		if secret == nil {
			return nil, model.Err("SECRET_NOT_FOUND", "Secret unavailable: "+ref.Name)
		}
		plain, err := c.store.Decrypt(secret.Revisions[ref.Revision])
		// Stop when encrypted protected data cannot be authenticated and decrypted.
		if err != nil {
			return nil, err
		}
		secrets[env] = plain
	}
	return secrets, nil
}

// executeOperation chooses one engine workflow without holding the controller state lock.
func (c *Controller) executeOperation(input operationInput) operationResult {
	result := operationResult{err: input.err, resourceRefs: map[string]string{}}
	// A durable cleanup marker proves runtime teardown already succeeded. Repeating it can return APP_NOT_FOUND.
	if input.err != nil || (input.resumePurge && len(input.postgresPurges) != 0) {
		return result
	}
	op := input.operation
	// Route runtime events back through controller sanitization and persistence.
	onEvent := func(event model.Event) { c.runtimeEvent(op.ID, event) }
	// Choose the runtime workflow represented by the accepted operation kind.
	switch op.Kind {
	// Run dependency binding and application replacement together.
	case "deploy":
		return c.executeDeployment(input, onEvent)
	case "cron-action":
		result.runID, result.err = c.executeCronAction(op)
	// Provision the approved private resource and optional restore.
	case "resource-resize":
		result.err = c.executeResourceResize(op, onEvent)
	// Provision the approved database instance.
	case "resource":
		result.err = c.executeResource(op, onEvent)
	// Run the accepted private-resource lifecycle operation.
	case "resource-action":
		result.err = c.executeResourceAction(op, onEvent)
	// Run an ordinary application lifecycle action for remaining operation kinds.
	default:
		if op.Kind == "action" {
			if handled, err := c.maybeExecuteWorkflowAppAction(op); handled {
				result.err = err
				return result
			}
		}
		if op.Kind == "action" && op.Action == "delete" && input.serviceCrons {
			result.err = c.reconcileServiceCrons(model.Project{Name: op.Name}, model.DeployContext{}, op.Actor, op.ID, nil)
			if result.err != nil {
				return result
			}
		}
		result.err = c.opts.Runtime.Action(c.ctx, op.Name, op.Action, model.ActionContext{Purge: op.Purge, Application: input.previous, OnEvent: onEvent})
	}
	return result
}

// runtimeEvent records only approved step names and levels, never arbitrary engine messages.
func (c *Controller) runtimeEvent(id string, event model.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	level := "info"
	// Preserve error severity without trusting arbitrary engine messages.
	if event.Level == "error" {
		level = "error"
		// Preserve warning severity without trusting arbitrary engine messages.
	} else if event.Level == "warn" {
		level = "warn"
	}
	message := "Runtime step transition"
	// Expose only known safe runtime step names.
	switch event.Step {
	// Expose only known step names, never arbitrary runtime event text.
	case "pull", "stop-old", "health", "route", "certificate", "ready", "cleanup", "resource-pull":
		message = "Runtime step: " + event.Step
	}
	c.log(message, id, level)
}

// executeDeployment resolves private dependency bindings before invoking the app runtime.
func (c *Controller) executeDeployment(input operationInput, onEvent func(model.Event)) operationResult {
	op := input.operation
	if op.Spec.Kind == "memory" {
		return c.executeMemoryDeployment(op)
	}
	if op.Spec.Kind == model.CronKind {
		return c.executeCronDeployment(input)
	}
	if op.Spec.Kind == model.WorkflowKind {
		return c.executeWorkflowAppDeployment(input)
	}
	workflowBindings, workflowErr := c.executeWorkflow(op)
	// Package provisioning and output publication must complete before deploying the app.
	if workflowErr != nil {
		return operationResult{err: workflowErr}
	}
	// Only explicitly declared package outputs become app environment values.
	for key, value := range workflowBindings.bindings {
		input.secrets[key] = value
	}
	bindings, networks, refs, err := c.executeDependencies(c.ctx, op, onEvent)
	result := operationResult{resourceRefs: refs, err: err}
	// Do not deploy the application when dependency preparation fails.
	if err != nil {
		return result
	}
	// Inject only the approved private bindings into deployment environment values.
	for key, value := range bindings {
		input.secrets[key] = value
	}
	deployContext := model.DeployContext{OperationID: op.ID, Secrets: input.secrets, DependencyNetworks: append(networks, workflowBindings.networks...), Previous: input.previous, OnEvent: onEvent}
	result.deployment, result.err = c.opts.Runtime.Deploy(c.ctx, op.Spec, deployContext)
	// Only healthy application replacement authorizes the reviewed after-success hooks.
	if result.err == nil {
		result.deployed = true
		if input.serviceCrons {
			result.err = c.reconcileServiceCrons(op.Spec, deployContext, op.Actor, op.ID, op.SecretRefs)
			result.cronReconcilePending = result.err != nil
			if result.err != nil {
				return result
			}
		}
		_, result.err = c.executeWorkflowPhase(op, true)
	}
	return result
}

// executeResource provisions a durable instance before optionally restoring its approved backup.
func (c *Controller) executeResource(op *Operation, onEvent func(model.Event)) error {
	_, _, err := c.provisionResource(c.ctx, *op.ResourceSpec, op.ID, onEvent)
	// Restore only after the approved target resource was provisioned successfully.
	if err == nil && op.RestoreBackupID != "" {
		err = c.executeRestore(c.ctx, op, onEvent)
	}
	return err
}

// executeResourceAction reads credentials under lock and performs the engine action outside it.
func (c *Controller) executeResourceAction(op *Operation, onEvent func(model.Event)) error {
	c.mu.Lock()
	credentials, err := c.resourceCredentials(op.Name, *op.ResourceSpec)
	c.mu.Unlock()
	// Require stable protected resource credentials before invoking runtime work.
	if err != nil {
		return err
	}
	return c.opts.ResourceManager.Action(c.ctx, op.Name, op.Action, model.ResourceContext{Credentials: credentials, OperationID: op.ID, Purge: op.Purge, OnEvent: onEvent})
}

// finishOperation persists the terminal result, retaining a recovery marker if persistence fails.
// The caller holds the state lock.
func (c *Controller) finishOperation(op *Operation, result operationResult) {
	defer c.signalJobChange()
	// Record a safe terminal failure when runtime work did not succeed.
	if result.err != nil {
		// Preserve the observed healthy deployment when a post-readiness hook fails.
		if result.deployed {
			c.recordDeployment(op, result)
		}
		c.failOperation(op, result.err)
	} else {
		c.recordSuccessfulOperation(op, result)
		c.supersedeInterrupted(op)
		op.Status = "succeeded"
		c.log("Operation succeeded", op.ID, "info")
	}
	// Retain an actionable recovery marker when the terminal result cannot be saved.
	if err := c.saveOperationWorkflow(op, "execution-finished"); err != nil {
		op.Status = "interrupted"
		op.Error = &model.Error{Code: "STATE_WRITE_FAILED", Message: "Runtime completed but durable result could not be saved; inspect before retry"}
	}
}

// failOperation preserves curated Hostlier error messages while sanitizing untyped runtime errors.
func (c *Controller) failOperation(op *Operation, err error) {
	// Mark a failed provisioned resource so later status exposes the failure.
	if op.Kind == "resource" && c.state.Resources[op.Name] != nil && !resourcePackagePreflight(err) {
		c.state.Resources[op.Name].Status = "failed"
	}
	op.Status = "failed"
	op.Error = c.publicOperationError(err, "RUNTIME_FAILED", "Runtime operation failed; inspect server diagnostics")
	c.log("Operation failed", op.ID, "error")
	// A fixed-stage marker is useful after Nginx rolls back its temporary
	// challenge include. Keep it in the root-only file, never public events.
	if stage := protectedFailureStage(err); stage != "" && c.opts.LogPath != "" {
		c.appendLog(LogEntry{Timestamp: c.opts.Now().UTC().Format(time.RFC3339Nano), Level: "error", Message: "Nginx activation failed at " + stage, OperationID: op.ID, Application: op.Name})
	}
}

// publicOperationError preserves curated Hostlier model.Error codes and redacted messages
// while keeping untyped runtime or driver errors strictly sanitized.
func (c *Controller) publicOperationError(err error, fallbackCode, fallbackMessage string) *model.Error {
	code, message := fallbackCode, fallbackMessage
	var typed *model.Error
	// Expose bounded curated Hostlier errors rather than discarding actionable messages.
	if errors.As(err, &typed) && safeCode.MatchString(typed.Code) {
		code = typed.Code
		// Redact retained secret material before exposing any curated error message.
		if trimmed := strings.TrimSpace(typed.Message); trimmed != "" {
			message = c.sanitizePublicMessage(trimmed)
		}
	}
	// Surface strictly validated static reason codes from clean pre-mutation package failures.
	if reason := workflow.ReasonOf(err); reason != "" {
		message = "Package execution failed before changing external resources (" + reason + "); fix configuration and retry"
	}
	return &model.Error{Code: code, Message: message}
}

// sanitizePublicMessage redacts secrets, normalizes whitespace, and bounds curated error text.
func (c *Controller) sanitizePublicMessage(message string) string {
	// Remove retained plaintext secrets and managed resource credentials whenever the encrypted store is attached.
	if c.store != nil {
		message = c.redactResource(c.redact(message))
	}
	message = strings.ReplaceAll(message, "\r", " ")
	message = strings.ReplaceAll(message, "\n", " ")
	// Keep persisted error messages bounded to a compact display size on UTF-8 rune boundaries.
	if len(message) > 512 {
		cut := 0
		for i := range message {
			if i > 512 {
				break
			}
			cut = i
		}
		if cut == 0 || !utf8.ValidString(message[:cut]) {
			message = strings.ToValidUTF8(message[:512], "")
		} else {
			message = message[:cut]
		}
	}
	return message
}

func protectedFailureStage(err error) string {
	var diagnostic interface{ DiagnosticStage() string }
	if errors.As(err, &diagnostic) {
		stage := diagnostic.DiagnosticStage()
		if safeDiagnosticStage.MatchString(stage) {
			return stage
		}
	}
	return ""
}

// recordSuccessfulOperation updates only the state owned by the completed operation kind.
func (c *Controller) recordSuccessfulOperation(op *Operation, result operationResult) {
	// Update only the durable state owned by the completed operation kind.
	switch op.Kind {
	// Activate the new deployment and preserve rollback history.
	case "deploy":
		c.recordDeployment(op, result)
	case "cron-action":
		c.recordCronAction(op, result.runID)
	// Update resource lifecycle state and approved purge effects.
	case "resource-action":
		c.recordResourceAction(op)
	// Provisioning and allocation maintenance already persisted the resource state.
	case "resource", "resource-resize":
	// Update application lifecycle state for the remaining action kind.
	default:
		c.recordApplicationAction(op)
	}
}

// recordDeployment appends an immutable rollback revision and activates the new deployment.
func (c *Controller) recordDeployment(op *Operation, result operationResult) {
	deployment := result.deployment
	deployment.Name = op.Spec.Name
	deployment.URL = op.Spec.Route
	if op.Spec.Kind != model.CronKind {
		deployment.Status = "running"
		// Scaling to zero persists the stopped state across controller restarts.
		if model.DesiredReplicas(op.Spec) == 0 {
			deployment.Status = "stopped"
		}
	}
	revisions := []Revision{}
	// Preserve previous revisions so rollback remains available after replacement.
	if prior := c.state.Applications[op.Name]; prior != nil {
		revisions = prior.Revisions
	}
	revision := Revision{ResourceRefs: result.resourceRefs, ID: op.ID, Spec: op.Spec, SecretRefs: op.SecretRefs}
	revisions = append(revisions, revision)
	c.state.Applications[op.Name] = &Application{CronReconcilePending: result.cronReconcilePending, ProductPolicy: c.nextProductPolicy(op.Spec), ResourceRefs: result.resourceRefs, Deployment: deployment, Spec: op.Spec, SecretRefs: op.SecretRefs, Revision: op.ID, Revisions: revisions}
	c.state.Applications[op.Name].MemorySources = op.MemorySources
	c.recordSwarmDeployment(op)
	c.reconcileServiceAutoBackups(op)
	if op.Spec.Kind == model.WorkflowKind {
		_ = c.syncWorkflowAPIGatewayLocked()
	}
}

// actionStatus maps lifecycle actions to their durable observed state.
func actionStatus(action string) string {
	// Translate the completed lifecycle action into retained resource state.
	switch action {
	// Keep ordinary deletion visible as a retained deleted record.
	case "delete":
		return "deleted"
	// Record stopped instances without discarding their data.
	case "stop":
		return "stopped"
	// Treat successful start and restart actions as running.
	default:
		return "running"
	}
}

// recordResourceAction retains data and credentials unless purge was explicitly approved.
func (c *Controller) recordResourceAction(op *Operation) {
	c.state.Resources[op.Name].Status = actionStatus(op.Action)
	// Discard retained data only after explicit purge approval.
	if op.Purge {
		delete(c.state.ResourceCredentials, op.Name)
		delete(c.state.Resources, op.Name)
	}
}

// recordApplicationAction retains rollback history until an explicit data purge.
func (c *Controller) recordApplicationAction(op *Operation) {
	// Update lifecycle state only for an application that still exists.
	if app := c.state.Applications[op.Name]; app != nil {
		if op.Purge {
			isWorkflow := app.Spec.Kind == model.WorkflowKind
			// A successful runtime purge retires the app and its controller-owned secrets together.
			c.disableServiceAutoBackups(op.Name)
			delete(c.state.Applications, op.Name)
			for name, secret := range c.state.Secrets {
				if secret.Owner == op.Name {
					c.deleteSecretState(name)
				}
			}
			if isWorkflow {
				_ = c.syncWorkflowAPIGatewayLocked()
			}
			return
		}
		app.Status = actionStatus(op.Action)
		if app.Status == "deleted" {
			c.disableServiceAutoBackups(op.Name)
		}
		if app.Spec.Kind == model.WorkflowKind {
			_ = c.syncWorkflowAPIGatewayLocked()
		}
	}
}

// supersedeInterrupted releases obsolete route reservations after successful recovery or deletion.
func (c *Controller) supersedeInterrupted(op *Operation) {
	// Only a replacement deployment or deletion can release interrupted reservations.
	if op.Kind != "deploy" && !((op.Kind == "action" || op.Kind == "cron-action" && op.CronJob == "") && op.Action == "delete") {
		return
	}
	for _, prior := range c.state.Operations {
		// Release only older interrupted deployments belonging to the replaced application.
		if prior.ID != op.ID && prior.Kind == "deploy" && prior.Name == op.Name && prior.Status == "interrupted" {
			prior.Status = "superseded"
			prior.SupersededBy = op.ID
			prior.Error = &model.Error{Code: "SUPERSEDED", Message: "A later approved operation replaced this interrupted deployment"}
		}
	}
}
