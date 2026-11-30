package runtime

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"

	"hostlier/internal/config"
	"hostlier/internal/model"
)

// workflowNamespace separates transient runs from application and cron namespaces.
func (k *K3s) workflowNamespace(id string) string {
	return "hostlier-workflow-" + k.base.owner + "-" + shortHash(id)
}

// workflowLabels bind every transient resource to its controller and complete run identity.
func (k *K3s) workflowLabels(id string) map[string]string {
	labels := k.base.labels("workflow-" + shortHash(id))
	labels["io.hostlier.kind"] = "workflow"
	labels["io.hostlier.workflow"] = shortHash(id)
	return labels
}

// validateWorkflowExecution bounds resource requests before cluster access.
func validateWorkflowExecution(run model.WorkflowExecution) error {
	// Full run identities prevent callers from selecting arbitrary namespace paths.
	if !validWorkflowIdentity(run) {
		return errors.New("invalid workflow identity")
	}
	cpu, err := strconv.ParseFloat(run.CPU, 64)
	// Reject non-finite or out-of-range numeric CPU limits.
	if err != nil || !(cpu > 0 && cpu <= 64) {
		return errors.New("workflow CPU must be greater than zero and at most 64")
	}
	memory, err := config.ParseMemory(run.Memory)
	// Keep memory requests within the supported admission bounds.
	if err != nil || memory < 16<<20 || memory > 64<<30 {
		return errors.New("workflow memory must be between 16Mi and 64Gi")
	}
	// The cluster must retain a finite execution deadline without the controller.
	if run.TimeoutSeconds < 1 || run.TimeoutSeconds > 86400 {
		return errors.New("invalid workflow deadline")
	}
	return nil
}

// validWorkflowIdentity accepts only complete controller-generated run and executable digests.
func validWorkflowIdentity(run model.WorkflowExecution) bool {
	return len(run.ID) == 64 && digestPattern.MatchString("@sha256:"+run.ID) && digestPattern.MatchString("@sha256:"+run.Digest)
}

// ExecuteWorkflow starts the complete executable in a private, non-restarting Job and attaches its pipes.
func (k *K3s) ExecuteWorkflow(ctx context.Context, run model.WorkflowExecution, input io.Reader, output io.Writer) error {
	// Invalid limits cannot reach image import or object creation.
	if err := validateWorkflowExecution(run); err != nil {
		return err
	}
	node, err := k.securityNode(ctx)
	// Local containerd imports must run only on the verified local node.
	if err != nil {
		return err
	}
	// Image import must complete before a Job can reference its local tag.
	if err := k.importWorkflowImage(ctx, run); err != nil {
		return err
	}
	// Ownership checks apply to the namespace before any child can be created.
	for _, manifest := range k.workflowManifests(run, node) {
		// Stop at the first failed resource creation and let durable cleanup reconcile it.
		if err := k.apply(ctx, manifest); err != nil {
			return err
		}
	}
	args := []string{"kubectl", "--kubeconfig=" + k.options.Kubeconfig, "--context=default", "--request-timeout=0", "attach", "job/workflow", "-n", k.workflowNamespace(run.ID), "-c", "workflow", "--stdin", "--quiet", "--pod-running-timeout=60s"}
	return k.workflowCommand(ctx, args, input, output)
}

// workflowManifests denies all ingress, permits outbound internet/DNS egress, and grants no host mounts or Kubernetes credentials.
func (k *K3s) workflowManifests(run model.WorkflowExecution, node string) []map[string]any {
	ns, labels := k.workflowNamespace(run.ID), k.workflowLabels(run.ID)
	// Every child object carries the same namespace and controller ownership labels.
	metadata := func(name string) map[string]any {
		return map[string]any{"name": name, "namespace": ns, "labels": labels}
	}
	nsLabels := k.workflowLabels(run.ID)
	nsLabels["pod-security.kubernetes.io/enforce"] = "restricted"
	limits := map[string]string{"cpu": run.CPU, "memory": run.Memory, "ephemeral-storage": "512Mi"}
	container := map[string]any{"name": "workflow", "image": k.workflowImageName(run), "imagePullPolicy": "Never", "stdin": true, "stdinOnce": true,
		"resources":       map[string]any{"requests": limits, "limits": limits},
		"securityContext": map[string]any{"runAsNonRoot": true, "runAsUser": 65532, "runAsGroup": 65532, "readOnlyRootFilesystem": true, "allowPrivilegeEscalation": false, "capabilities": map[string]any{"drop": []string{"ALL"}}, "seccompProfile": map[string]string{"type": "RuntimeDefault"}},
		"volumeMounts":    []any{map[string]any{"name": "work", "mountPath": "/work"}}}
	pod := map[string]any{"nodeName": node, "restartPolicy": "Never", "automountServiceAccountToken": false, "terminationGracePeriodSeconds": 5,
		"securityContext": map[string]any{"fsGroup": 65532}, "containers": []any{container}, "volumes": []any{map[string]any{"name": "work", "emptyDir": map[string]string{"sizeLimit": "256Mi"}}}}
	egress := []any{
		map[string]any{"to": []any{map[string]any{"namespaceSelector": map[string]any{"matchLabels": map[string]string{"kubernetes.io/metadata.name": "kube-system"}}}}, "ports": []any{map[string]any{"protocol": "UDP", "port": 53}, map[string]any{"protocol": "TCP", "port": 53}}},
		map[string]any{"to": []any{map[string]any{"ipBlock": map[string]any{"cidr": "0.0.0.0/0", "except": []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "127.0.0.0/8", "169.254.0.0/16"}}}}},
	}
	return []map[string]any{
		{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": ns, "labels": nsLabels}},
		{"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": metadata("isolation"), "spec": map[string]any{"podSelector": map[string]any{}, "policyTypes": []string{"Ingress", "Egress"}, "ingress": []any{}, "egress": egress}},
		{"apiVersion": "batch/v1", "kind": "Job", "metadata": metadata("workflow"), "spec": map[string]any{"backoffLimit": 0, "activeDeadlineSeconds": run.TimeoutSeconds, "ttlSecondsAfterFinished": 300, "template": map[string]any{"metadata": map[string]any{"labels": labels}, "spec": pod}}},
	}
}

// CleanupWorkflow confirms namespace deletion before releasing the run's local image reference.
func (k *K3s) CleanupWorkflow(ctx context.Context, run model.WorkflowExecution) error {
	// Cleanup uses the same exact identity and bounds as execution.
	if err := validateWorkflowExecution(run); err != nil {
		return err
	}
	ns := k.workflowNamespace(run.ID)
	object, err := k.get(ctx, "namespace", ns, "")
	// An unreadable namespace cannot be assumed absent or safe to delete.
	if err != nil {
		return err
	}
	// Even another resource owned by this controller must not be adopted as a workflow.
	if object != nil {
		meta, _ := object["metadata"].(map[string]any)
		labels, _ := meta["labels"].(map[string]any)
		// Ownership must match both this controller and the exact workflow identity.
		if !k.owned(object) || labels["io.hostlier.kind"] != "workflow" || labels["io.hostlier.workflow"] != shortHash(run.ID) {
			return model.Err("OWNERSHIP", "Refusing to delete an unowned workflow namespace")
		}
		// Confirm namespace deletion before releasing its executable image.
		if err := k.remove(ctx, "namespace", ns, ""); err != nil {
			return err
		}
	}
	// Reclaim partial imports left by a controller crash as well as completed image references.
	if err := k.removeWorkflowImage(ctx, run); err != nil {
		return err
	}
	return os.RemoveAll(k.workflowImageDirectory(run))
}

// removeWorkflowImage tolerates response loss by checking exact reference absence on every retry.
func (k *K3s) removeWorkflowImage(ctx context.Context, run model.WorkflowExecution) error {
	var output bytes.Buffer
	image := k.workflowImageName(run)
	// The exact containerd name filter cannot enumerate or remove unrelated images.
	if err := k.workflowCommand(ctx, []string{"ctr", "-n", "k8s.io", "images", "list", "--quiet", "name==" + image}, nil, &output); err != nil {
		return err
	}
	// Missing image references already satisfy idempotent cleanup.
	if strings.TrimSpace(output.String()) == "" {
		return nil
	}
	// Unexpected filter results cannot authorize deleting a different image.
	if strings.TrimSpace(output.String()) != image {
		return errors.New("unexpected workflow image identity")
	}
	return k.workflowCommand(ctx, []string{"ctr", "-n", "k8s.io", "images", "remove", image}, nil, io.Discard)
}
