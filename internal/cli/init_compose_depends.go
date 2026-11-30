package cli

import (
	"fmt"
	"gopkg.in/yaml.v3"
)

// composeLongDependencies accepts the canonical form produced by Compose's override merger.
func composeLongDependencies(node *yaml.Node) ([]string, error) {
	entries, err := composeMapping(node, "depends_on", nil)
	if err != nil || len(entries) > 64 { // Bound topology independently of source syntax.
		return nil, fmt.Errorf("Compose depends_on must contain at most 64 service dependencies")
	}
	for name, declaration := range entries { // Only ordinary required startup edges have an implemented deployment contract.
		if !composeNames.MatchString(name) {
			return nil, fmt.Errorf("Invalid Compose dependency name")
		}
		if err := composeDependencyCondition(declaration); err != nil {
			return nil, err
		}
	}
	return composeSortedKeys(entries), nil
}

// composeDependencyCondition prevents readiness, optionality and restart behavior from being silently discarded.
func composeDependencyCondition(node *yaml.Node) error {
	fields, err := composeMapping(node, "dependency", []string{"condition", "required", "restart"})
	if err != nil {
		return err
	}
	if condition := fields["condition"]; condition != nil && condition.Value != "service_started" { // Healthy and completed dependencies need a different lifecycle contract.
		return fmt.Errorf("Compose dependency conditions support service_started only")
	}
	for key, expected := range map[string]bool{"required": true, "restart": false} { // False optionality and true restart propagation cannot be inferred from startup ordering.
		if node := fields[key]; node != nil {
			var value bool
			if node.Tag != "!!bool" || node.Decode(&value) != nil || value != expected {
				return fmt.Errorf("Compose optional dependencies and dependency restart propagation are unsupported")
			}
		}
	}
	return nil
}
