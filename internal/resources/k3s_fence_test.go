package resources

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"hostlier/internal/model"
)

func TestK3sFenceIsolatesAndReleases(t *testing.T) {
	dir := t.TempDir()
	objects := map[string]map[string]any{}
	var appliedPolicies []map[string]any
	var deletedServices int

	raw, err := New(Options{
		Type:     "k3s",
		StateDir: dir,
		KubeRun: func(_ context.Context, args []string, input []byte) ([]byte, error) {
			if len(args) < 5 {
				return nil, nil
			}
			verb := args[4]
			switch verb {
			case "get":
				kind, name := args[5], args[6]
				obj, ok := objects[kind+"/"+name]
				if !ok {
					return nil, nil
				}
				return json.Marshal(obj)
			case "apply":
				var obj map[string]any
				if err := json.Unmarshal(input, &obj); err != nil {
					t.Fatal(err)
				}
				kind := obj["kind"].(string)
				meta := obj["metadata"].(map[string]any)
				key := normalizeKubeKind(kind) + "/" + meta["name"].(string)
				objects[key] = obj
				if kind == "NetworkPolicy" {
					appliedPolicies = append(appliedPolicies, obj)
				}
				return []byte("configured"), nil
			case "delete":
				kind, name := args[5], args[6]
				delete(objects, kind+"/"+name)
				if kind == "service" && name == "engine" {
					deletedServices++
				}
				return []byte("deleted"), nil
			}
			return nil, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	m := raw.(*K3sManager)
	spec := model.ResourceSpec{Name: "db", Type: "postgres", Image: Images["postgres"], Storage: "1Gi"}
	ns := m.namespace("db")
	objects["namespace/"+ns] = map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": ns, "labels": m.labels("db")}}
	objects["service/engine"] = m.engineService(spec)
	if err := m.save(map[string]record{"db": {
		Resource: model.Resource{Name: "db", Type: "postgres", RuntimeID: "engine", Network: ns, Status: "running"},
		Spec:     spec,
		Volume:   "data",
	}}); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	op := model.ResourceContext{OperationID: "upgrade-1"}
	if err := m.Fence(ctx, "db", true, op); err != nil {
		t.Fatalf("Fence(true) failed: %v", err)
	}
	if deletedServices != 1 {
		t.Fatalf("expected service/engine to be deleted on fence, got %d deletions", deletedServices)
	}
	if _, exists := objects["service/engine"]; exists {
		t.Fatal("service/engine still exists after fence")
	}
	if len(appliedPolicies) != 1 {
		t.Fatalf("expected 1 NetworkPolicy apply, got %d", len(appliedPolicies))
	}
	specMap := appliedPolicies[0]["spec"].(map[string]any)
	if ingress, _ := specMap["ingress"].([]any); len(ingress) != 0 {
		t.Fatalf("expected deny-all empty ingress while fenced, got %#v", ingress)
	}
	if types, _ := specMap["policyTypes"].([]any); !slices.Contains(types, any("Ingress")) {
		t.Fatalf("expected Ingress policyType, got %#v", types)
	}

	// Competing workflow cannot acquire or release another operation's fence.
	if err := m.Fence(ctx, "db", true, model.ResourceContext{OperationID: "other-op"}); !code(err, "RECOVERY_FENCE") {
		t.Fatalf("expected RECOVERY_FENCE for competing op, got %v", err)
	}
	if err := m.Fence(ctx, "db", false, model.ResourceContext{OperationID: "other-op"}); !code(err, "RECOVERY_FENCE") {
		t.Fatalf("expected RECOVERY_FENCE on release by competing op, got %v", err)
	}

	// Release restores normal ingress policy and ClusterIP Service and clears persisted fence.
	if err := m.Fence(ctx, "db", false, op); err != nil {
		t.Fatalf("Fence(false) failed: %v", err)
	}
	if _, exists := objects["service/engine"]; !exists {
		t.Fatal("service/engine not restored after release")
	}
	if len(appliedPolicies) != 2 {
		t.Fatalf("expected 2 NetworkPolicy applies, got %d", len(appliedPolicies))
	}
	restoredSpec := appliedPolicies[1]["spec"].(map[string]any)
	if ingress, _ := restoredSpec["ingress"].([]any); len(ingress) != 1 {
		t.Fatalf("expected normal ingress rule after release, got %#v", ingress)
	}
	state, err := m.read()
	if err != nil {
		t.Fatal(err)
	}
	if state["db"].RecoveryFence != "" {
		t.Fatalf("expected cleared RecoveryFence, got %q", state["db"].RecoveryFence)
	}

	// Idempotent retry of release succeeds.
	if err := m.Fence(ctx, "db", false, op); err != nil {
		t.Fatalf("idempotent Fence(false) failed: %v", err)
	}

	// Reject externally exposed NodePort Service.
	objects["service/engine"] = map[string]any{
		"apiVersion": "v1",
		"kind":       "Service",
		"metadata":   m.meta("db", "engine"),
		"spec":       map[string]any{"type": "NodePort"},
	}
	if err := m.Fence(ctx, "db", true, op); !code(err, "RECOVERY_FENCE") {
		t.Fatalf("expected RECOVERY_FENCE for NodePort service, got %v", err)
	}
}

func normalizeKubeKind(kind string) string {
	switch kind {
	case "NetworkPolicy":
		return "networkpolicy"
	case "Service":
		return "service"
	case "Namespace":
		return "namespace"
	default:
		return kind
	}
}
