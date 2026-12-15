package cli

import (
	"context"
	"io"

	"hostlier/internal/buildinfo"
	"hostlier/internal/model"
)

// Run executes a CLI invocation with production dependencies.
func Run(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	return RunWithOptions(ctx, args, in, out, errOut, Options{})
}

// RunWithOptions parses and dispatches one invocation with injectable dependencies.
func RunWithOptions(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer, options Options) error {
	parsed, err := parseInvocation(args)
	// Reject malformed arguments, output flags or group actions before reading credentials or contacting a controller.
	if err != nil {
		return err
	}
	s := newSession(ctx, parsed, in, out, errOut, options)
	// Print CLI version without opening profiles or contacting a controller.
	if s.flags["help"] == "" && (s.command == "version" || s.flags["cli-version"] != "") {
		return s.showVersion()
	}
	// Answer help before opening profiles or contacting a controller.
	if s.showHelp() {
		return nil
	}
	if s.command == "telemetry" {
		return s.telemetryCommand()
	}
	if s.command == "approve" {
		return s.approveCommand()
	}
	if s.command == "security" && s.sub == "keygen" {
		return s.securityKeygen()
	}
	// Fleet aliases launch the separate controller executable.
	if s.command == "agent" {
		return s.controllerProcess()
	}
	local := map[string]func() error{"secret": s.localSecret, "workflow": s.localWorkflow, "minion": s.minionCommand, "sdk": s.sdk, "ui": s.ui, "skills": s.skills, "schema": s.schema, "validate": s.validate, "server": s.server, "disconnect": s.disconnect, "connect": s.connect, "reauth": s.reauth, "init": s.init, "package": s.packages, "controller": s.localController}
	// Run commands whose work is confined to local configuration or enrollment.
	if handler := local[s.command]; handler != nil {
		return handler()
	}
	return s.projectOrRemoteCommand()
}

// projectOrRemoteCommand lets selected package plans run before controller discovery.
func (s *session) projectOrRemoteCommand() error {
	s.applyProjectTargetHost()
	// Source project commands can select an installed package without a controller profile.
	if projectHookCommand(s.command) {
		handled, err := s.runSelectedPackage()
		// A selected package owns the invocation, including its failure path.
		if handled || err != nil {
			return err
		}
	}
	return s.remoteCommand()
}

// localController forwards daemon operations without linking their implementation.
func (s *session) localController() error {
	// Status and logs continue to use authenticated remote requests.
	switch s.sub {
	case "run": // Run the detached service entry point.
		return s.controllerProcess()
	case "backup", "restore", "recover": // Offline recovery owns the writer lock.
		return s.controllerProcess()
	default: // Other controller commands use the ordinary authenticated connection.
		return s.remoteCommand()
	}
}

// remoteCommand enforces approval requirements before opening an authenticated connection.
func (s *session) remoteCommand() error {
	// Reject noninteractive mutation or --yes before contacting the controller.
	if s.requiresApproval() && s.flags["yes"] != "" {
		return s.approve("")
	}
	// Require a usable authenticated connection before dispatching remote commands.
	if err := s.connectRemote(); err != nil {
		return err
	}
	return s.authRecoveryHint(s.dispatch())
}

// dispatch selects an authenticated command handler without mixing command behavior.
func (s *session) dispatch() error {
	// Cron commands manage scheduled jobs through their dedicated handler.
	if s.command == "cron" {
		return s.cronCommand()
	}
	if s.command == "authorize" {
		return s.authorize()
	}
	if s.command == "authorizations" {
		return s.authorizations()
	}
	if s.command == "hosts" {
		return s.hosts()
	}
	// Human-security commands use the same authenticated transport but separate passkey authority.
	if s.command == "security" {
		return s.security()
	}
	// Approval observation can resume an interrupted CLI without resubmitting the mutation.
	if s.command == "approval" {
		return s.approval()
	}
	handlers := map[string]func() error{"function": s.functionCommand, "token": s.accessToken, "swarm": s.swarmCommand, "memory": s.memoryCommand, "tunnel": s.tunnelCommand, "fused": s.fused, "backup": s.backup, "ui": s.ui, "operation": s.operation, "scale": s.scale, "sidecar": s.sidecar, "product": s.product, "workflow": s.workflow, "usage": s.usage, "resource": s.resource, "plan": s.deploy, "deploy": s.deploy, "update": s.deploy, "rollback": s.deploy, "list": s.list, "doctor": s.doctor, "status": s.status, "start": s.lifecycle, "stop": s.lifecycle, "restart": s.lifecycle, "delete": s.lifecycle, "logs": s.logs, "controller": s.controllerCommand, "pairing": s.pairing, "clients": s.clients, "secret": s.secret, "domains": s.domains, "invites": s.invites}
	// Dispatch only recognized authenticated commands.
	if handler := handlers[s.command]; handler != nil {
		return handler()
	}
	return model.Err("UNSUPPORTED_COMMAND", "Unsupported command; run hostlier help for supported commands")
}

// requiresApproval identifies commands that reject noninteractive mutation before connecting.
func (s *session) requiresApproval() bool {
	// Limit resource approval gating to provisioning and restore commands.
	if s.command == "resource" {
		return s.sub == "create" || s.sub == "restore"
	}
	return s.deploymentApproval()
}

// deploymentApproval groups commands that change deployment or retained workflow state.
func (s *session) deploymentApproval() bool {
	// Every ordinary deployment or scale needs an interactive review.
	switch s.command {
	case "deploy", "update", "rollback", "scale", "sidecar": // Deployment variants share the approval boundary.
		return true
	case "product": // Product planning is read-only.
		return s.sub == "deploy"
	case "workflow": // Inspecting recovery state is read-only.
		return s.sub == "reconcile" || s.sub == "reconcile-step" || s.sub == "run" || s.sub == "resume" || s.sub == "cancel"
	}
	return false
}

// parseInvocation parses flags, rejects conflicting output formats and routes group actions.
func parseInvocation(args []string) (arguments, error) {
	parsed, err := parse(args)
	// Malformed command arguments never create invocation state.
	if err != nil {
		return parsed, err
	}
	// Conflicting output formats are rejected before any work starts.
	if err = validateOutputFlags(parsed.flags); err != nil {
		return parsed, err
	}
	parsed, err = routeArguments(parsed)
	// Validate the normalized command so grouped app deploy and deploy accept the same flags.
	if err != nil {
		return parsed, err
	}
	return parsed, validateInvocationFlags(parsed)
}

// validateInvocationFlags enforces command-scoped flags after grouped command normalization.
func validateInvocationFlags(parsed arguments) error {
	// Reject repeated --compose or --profile outside hostlier init (including grouped hostlier app init).
	if len(parsed.args) == 0 || parsed.args[0] != "init" {
		if len(parsed.repeated["compose"]) > 1 {
			return model.Err("ARGUMENTS", "Duplicate --compose")
		}
		if len(parsed.repeated["profile"]) > 1 {
			return model.Err("ARGUMENTS", "Duplicate --profile")
		}
	}
	// The UI template switch belongs to project creation (evaluated after grouped command routing).
	if parsed.flags["ui"] != "" && !supportsUIInit(parsed) {
		return model.Err("ARGUMENTS", "--ui requires hostlier init --package NAME")
	}
	// Swarm selectors only apply to commands supporting swarm filtering.
	if err := validateSwarmSelectionFlags(parsed); err != nil {
		return err
	}
	// Deploy-time variable flags are limited to supported commands and valid syntax.
	if err := validateVarFlags(parsed); err != nil {
		return err
	}
	// Deleted-item expansion belongs only to list commands that support it.
	if parsed.flags["all"] != "" && !supportsAllFlag(parsed.args) {
		return model.Err("ARGUMENTS", "--all requires hostlier list, hostlier app list or hostlier function list")
	}
	return validatePackageScopeFlags(parsed)
}

// validatePackageScopeFlags restricts package-specific flags to their owning commands.
func validatePackageScopeFlags(parsed arguments) error {
	// Limit --local overrides to package administration commands.
	if parsed.flags["local"] != "" && !supportsLocalFlag(parsed.args) {
		return model.Err("ARGUMENTS", "--local requires hostlier package")
	}
	isPackageInstall := len(parsed.args) > 1 && parsed.args[0] == "package" && parsed.args[1] == "install"
	// Limit --upload overrides to package installation commands.
	if parsed.flags["upload"] != "" && !isPackageInstall {
		return model.Err("ARGUMENTS", "--upload requires hostlier package install")
	}
	// Reject --auth-secret on non-install package commands such as package available/list/describe.
	if parsed.flags["auth-secret"] != "" && supportsLocalFlag(parsed.args) && !isPackageInstall {
		return model.Err("ARGUMENTS", "--auth-secret requires hostlier package install")
	}
	// Only local project lifecycle commands can claim a package selection.
	if _, ok := parsed.flags["package"]; ok && !supportsPackageFlag(parsed.args) {
		return model.Err("ARGUMENTS", "--package is supported by init, plan, deploy and update")
	}
	return nil
}

// supportsLocalFlag restricts --local to package administration invocations.
func supportsLocalFlag(args []string) bool {
	return len(args) > 0 && args[0] == "package"
}

// supportsPackageFlag restricts --package to local project lifecycle commands.
func supportsPackageFlag(args []string) bool {
	return len(args) > 0 && (args[0] == "init" || projectHookCommand(args[0]))
}

// showVersion prints the Hostlier CLI build version in text or structured output.
func (s *session) showVersion() error {
	if len(s.parsed.args) > 1 {
		return model.Err("ARGUMENTS", "Usage: hostlier version [--json]")
	}
	info := buildinfo.Current()
	if s.flags["json"] != "" || s.flags["toon"] != "" {
		return s.print(info)
	}
	s.message(info.String("hostlier"))
	return nil
}
