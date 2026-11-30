package workflowkit

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"hostlier/pkg/packagekit"
	"hostlier/pkg/workflow"
)

// Deployment describes an approved dependency graph using the established Hostlier wire format.
type Deployment = workflow.Spec

// DeploymentStep binds an activity to an installed package and its reviewed inputs.
type DeploymentStep = workflow.Step

// DeploymentProduct retains a named release in the controller's reviewed project.
type DeploymentProduct = workflow.ProductIdentity

// DeploymentPolicy constrains subsequent changes to deployed product resources.
type DeploymentPolicy = workflow.ProductPolicy

// DeploymentRequest carries controller-selected identity, preparation and protected input values.
type DeploymentRequest = workflow.Request

// DeploymentPrepared separates public review from private apply input.
type DeploymentPrepared = workflow.Prepared

// DeploymentResult retains resource state and outputs beyond the execution's lifetime.
type DeploymentResult = workflow.Result

// DeploymentInspection reports authoritative evidence about an interrupted resource effect.
type DeploymentInspection = workflow.Inspection

// DeploymentCapability describes schemas and lifecycle capabilities without running user work.
type DeploymentCapability = workflow.Capability

const (
	ApplicationWorkflow = "application"
	DeploymentWorkflow  = "deployment"
	Completed           = workflow.Completed
	NotStarted          = workflow.NotStarted
	Uncertain           = workflow.Uncertain
)

// DeploymentActivity implements reviewed infrastructure effects within the common Activity builder.
type DeploymentActivity struct {
	Contract DeploymentCapability
	Plan     func(context.Context, DeploymentRequest) (DeploymentPrepared, error)
	Apply    func(context.Context, DeploymentRequest) (DeploymentResult, error)
	Inspect  func(context.Context, DeploymentRequest) (DeploymentInspection, error)
}

// BuildActivity validates one execution contract before registering or serving user work.
func BuildActivity(activity Activity) (Activity, error) {
	// An activity cannot mix checkpoint replay with infrastructure inspection authority.
	if activity.Deployment != nil {
		// Mixed authority is never inferred from callbacks.
		if activity.Run != nil || activity.ResumeSafe {
			return Activity{}, errors.New("deployment activities require inspection recovery")
		} // Mixed authority is never inferred from callbacks.
		d := *activity.Deployment
		// Preparation and execution remain separate boundaries.
		if d.Plan == nil || d.Apply == nil {
			return Activity{}, errors.New("deployment activity requires Plan and Apply")
		} // Preparation and execution remain separate boundaries.
		d.Contract.Version, d.Contract.Inspect = 1, d.Inspect != nil
		contract, err := cloneDeploymentContract(d.Contract)
		// A published provider contract cannot follow later caller mutations.
		if err != nil {
			return Activity{}, err
		}
		d.Contract = contract
		// Schemas must be valid before publishing a provider.
		if err := packagekit.Describe(&d, io.Discard); err != nil {
			return Activity{}, err
		} // Schemas must be valid before publishing a provider.
		activity.Deployment = &d
		return activity, nil
	}
	// Ordinary activity code is only invoked inside an application workflow attempt.
	if activity.Run == nil {
		return Activity{}, errors.New("activity requires Run or Deployment")
	}
	return activity, nil
}

// cloneDeploymentContract freezes schemas and binding names without invoking activity callbacks.
func cloneDeploymentContract(contract DeploymentCapability) (DeploymentCapability, error) {
	raw, err := json.Marshal(contract)
	// A non-JSON schema cannot become an installed provider contract.
	if err != nil {
		return DeploymentCapability{}, err
	}
	var result DeploymentCapability
	err = json.Unmarshal(raw, &result)
	return result, err
}

// Capability keeps deployment provider discovery compatible with installed Hostlier packages.
func (d *DeploymentActivity) Capability() workflow.Capability { return d.Contract }

// Handle dispatches only the existing reviewed package lifecycle protocol.
func (d *DeploymentActivity) Handle(ctx context.Context, request workflow.Request) (workflow.Response, error) {
	response := workflow.Response{Version: 1}
	// Operation selection comes from the controller, not arbitrary package arguments.
	switch request.Action {
	case "plan": // Produce an inert review without acquiring apply authority.
		value, err := d.Plan(ctx, request)
		response.Prepared = &value
		return response, err
	case "apply": // Execute only the prepared inputs retained in the approved request.
		value, err := d.Apply(ctx, request)
		response.Result = &value
		return response, err
	case "inspect", "reconcile": // Observation never grants permission to repeat an uncertain effect.
		if d.Inspect == nil {
			return response, errors.New("deployment activity does not support inspection")
		} // Unknown outcomes remain blocked.
		value, err := d.Inspect(ctx, request)
		response.Inspection = &value
		return response, err
	default: // No additional host capability is available through this adapter.
		return response, errors.New("unsupported deployment activity action")
	}
}

// Serve serves an installed deployment activity using the same bounded package protocol as legacy providers.
func (a Activity) Serve(ctx context.Context, input io.Reader, output io.Writer) error {
	// App activities require controller-recorded admission through their parent workflow.
	if a.Deployment == nil {
		return errors.New("application activities execute through BuildWorkflow")
	}
	return packagekit.Serve(ctx, a.Deployment, input, output)
}

// Describe writes static deployment activity schemas for hostlier package describe.
func (a Activity) Describe(output io.Writer) error {
	// App orchestration does not acquire a deployment provider entry point.
	if a.Deployment == nil {
		return errors.New("application activity has no deployment capability")
	}
	return packagekit.Describe(a.Deployment, output)
}

// buildDeployment freezes and validates an inert workflow graph before controller planning.
func buildDeployment(definition Definition) (*Program, error) {
	// Reviewed deployment graphs cannot embed an unreviewed application execution callback.
	if definition.Run != nil || len(definition.Activities) != 0 {
		return nil, errors.New("deployment workflows declare installed activities in Deployment.Steps")
	}
	// Both execution drivers expose a stable authored workflow identity.
	if !portableName.MatchString(definition.Name) || !portableName.MatchString(definition.Version) {
		return nil, errors.New("workflow requires a portable name and version")
	}
	raw, err := json.Marshal(definition.Deployment)
	// Invalid configuration must fail before producing a deployable definition.
	if err != nil {
		return nil, err
	}
	var spec Deployment
	// Copy the complete graph so later caller mutations cannot change the built definition.
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil, err
	}
	// Use the common definition's identity when no explicit product release was supplied.
	if spec.Product == nil {
		spec.Product = &DeploymentProduct{Name: definition.Name, Revision: definition.Version}
	}
	// Existing validation preserves lifecycle phases, dependency order and secret-reference rules.
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	definition.Deployment = &spec
	return &Program{definition: definition}, nil
}

// Kind identifies the execution driver without granting deployment authority.
func (p *Program) Kind() string {
	// A validated graph uses the controller's plan/approve/apply execution driver.
	if p.definition.Deployment != nil {
		return DeploymentWorkflow
	}
	return ApplicationWorkflow
}

// DeploymentSpec returns a copy suitable for the workflow field of a Hostlier project.
func (p *Program) DeploymentSpec() (Deployment, error) {
	// An application program cannot be converted into a privileged deployment plan.
	if p.definition.Deployment == nil {
		return Deployment{}, errors.New("application workflow has no deployment graph")
	}
	raw, err := json.Marshal(p.definition.Deployment)
	// Preserve errors rather than returning an empty reviewed graph.
	if err != nil {
		return Deployment{}, err
	}
	var result Deployment
	err = json.Unmarshal(raw, &result)
	return result, err
}
