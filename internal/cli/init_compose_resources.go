package cli

import (
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"hostlier/internal/config"
	"hostlier/internal/model"
)

// composeServiceResources retains exact portable limits, replica counts and shutdown durations.
func composeServiceResources(p *model.Project, fields map[string]*yaml.Node) error {
	top, err := composeLimits(fields, "cpus", "mem_limit")
	// Invalid limits must not become absent limits in the generated file.
	if err != nil {
		return err
	}
	deploy, limits, err := composeDeploy(fields["deploy"])
	// Unsupported scheduler semantics cannot be mistaken for ordinary replica counts.
	if err != nil {
		return err
	}
	resources, err := combineComposeLimits(top, limits)
	// Compose's duplicate resource declarations must agree exactly.
	if err != nil {
		return err
	}
	p.Resources = resources
	p.Replicas, err = composeReplicaCount(fields["scale"], deploy["replicas"])
	// Independent sidecar scaling is later rejected by whole-group validation.
	if err != nil {
		return err
	}
	p.Shutdown, err = composeShutdown(fields["stop_grace_period"])
	return err
}

// composeDeploy accepts only settings with an implemented Hostlier lifecycle equivalent.
func composeDeploy(node *yaml.Node) (map[string]*yaml.Node, model.Limits, error) {
	// No deployment stanza means no additional scheduling constraints.
	if node == nil || node.Tag == "!!null" {
		return nil, model.Limits{}, nil
	}
	fields, err := composeMapping(node, "deploy", []string{"replicas", "resources"})
	// Placement, update policies and restart policies require explicit runtime support.
	if err != nil {
		return nil, model.Limits{}, err
	}
	resource := fields["resources"]
	// Replicas can be declared independently of resource limits.
	if resource == nil {
		return fields, model.Limits{}, nil
	}
	resources, err := composeMapping(resource, "deploy.resources", []string{"limits"})
	// Reservations are not implemented for Hostlier v2 workload groups.
	if err != nil {
		return nil, model.Limits{}, err
	}
	limit := resources["limits"]
	// Empty resources are a valid declaration with no additional constraints.
	if limit == nil {
		return fields, model.Limits{}, nil
	}
	values, err := composeMapping(limit, "deploy.resources.limits", []string{"cpus", "memory"})
	// Unknown limits must never disappear during conversion.
	if err != nil {
		return nil, model.Limits{}, err
	}
	limits, err := composeLimits(values, "cpus", "memory")
	return fields, limits, err
}

// composeLimits normalizes equivalent Compose quantities before checking repeated declarations.
func composeLimits(fields map[string]*yaml.Node, cpuKey, memoryKey string) (model.Limits, error) {
	limits := model.Limits{}
	// CPU values use decimal cores in both configuration models.
	if node := fields[cpuKey]; node != nil {
		value, err := composeQuantity(node)
		// Structured quantities cannot be coerced to scalar resource requests.
		if err != nil {
			return limits, err
		}
		cpu, err := strconv.ParseFloat(value, 64)
		// Hostlier supports positive allocations with bounded precision, checked again by config validation.
		if err != nil || !(cpu >= 0.001 && cpu <= 1024) {
			return limits, fmt.Errorf("Compose CPU limits must be between 0.001 and 1024 cores")
		}
		limits.CPU = strconv.FormatFloat(cpu, 'f', -1, 64)
	}
	// Byte limits must be represented exactly, without silently rounding the allocation.
	if node := fields[memoryKey]; node != nil {
		var err error
		limits.Memory, err = composeMemory(node)
		return limits, err
	}
	return limits, nil
}

// composeQuantity admits numeric scalars and quoted quantities without interpolation.
func composeQuantity(node *yaml.Node) (string, error) {
	// Boolean, null and structured values do not name resource quantities.
	if node.Kind != yaml.ScalarNode || len(node.Value) > 64 || (node.Tag != "!!str" && node.Tag != "!!int" && node.Tag != "!!float") {
		return "", fmt.Errorf("Compose resource quantities must be literal strings or numbers")
	}
	return node.Value, nil
}

// composeMemory converts Compose's binary byte units into exact Hostlier Ki quantities.
func composeMemory(node *yaml.Node) (string, error) {
	value, err := composeQuantity(node)
	// Validation errors do not echo potentially interpolated or private source values.
	if err != nil {
		return "", err
	}
	parts := regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)(b|k|kb|m|mb|g|gb)?$`).FindStringSubmatch(strings.ToLower(value))
	// Retain Compose units rather than accepting a different quantity grammar accidentally.
	if parts == nil {
		return "", fmt.Errorf("Compose memory must be a literal byte quantity such as 512m or 1g")
	}
	amount, _ := new(big.Rat).SetString(parts[1])
	units := map[string]int64{"": 1, "b": 1, "k": 1 << 10, "kb": 1 << 10, "m": 1 << 20, "mb": 1 << 20, "g": 1 << 30, "gb": 1 << 30}
	amount.Mul(amount, new(big.Rat).SetInt64(units[parts[2]]))
	amount.Quo(amount, new(big.Rat).SetInt64(1024))
	// The existing Hostlier limit schema can encode only positive whole Ki or larger units.
	if !amount.IsInt() || amount.Sign() <= 0 {
		return "", fmt.Errorf("Compose memory must be a positive multiple of 1024 bytes for Hostlier")
	}
	quantity := amount.Num().String() + "Ki"
	// Reject overflow before a quantity can reach either runtime.
	if !config.ValidSize(quantity) {
		return "", fmt.Errorf("Compose memory exceeds Hostlier's supported allocation range")
	}
	return quantity, nil
}

// combineComposeLimits preserves either declaration while rejecting contradictory duplicates.
func combineComposeLimits(top, deploy model.Limits) (*model.Limits, error) {
	// Compose requires duplicate service and deployment limits to be consistent.
	if top.CPU != "" && deploy.CPU != "" && top.CPU != deploy.CPU || top.Memory != "" && deploy.Memory != "" && top.Memory != deploy.Memory {
		return nil, fmt.Errorf("Compose service and deploy resource limits must agree")
	}
	limits := model.Limits{CPU: defaultValue(top.CPU, deploy.CPU), Memory: defaultValue(top.Memory, deploy.Memory)}
	// Omitted limits retain the existing runtime's allocation defaults.
	if limits.CPU == "" && limits.Memory == "" {
		return nil, nil
	}
	return &limits, nil
}

// composeReplicaCount preserves an explicit scale, including zero, without accepting contradictions.
func composeReplicaCount(scale, replicas *yaml.Node) (*int, error) {
	var result *int
	// Top-level scale and deploy.replicas are alternate declarations of the same count.
	for _, node := range []*yaml.Node{scale, replicas} {
		// Omission retains the application's ordinary single-instance default.
		if node == nil {
			continue
		}
		value, err := strconv.Atoi(node.Value)
		// Counts must be literal nonnegative integers, never booleans or fractional quantities.
		if node.Kind != yaml.ScalarNode || err != nil || value < 0 || strconv.Itoa(value) != node.Value {
			return nil, fmt.Errorf("Compose replica counts must be nonnegative integers")
		}
		// No declaration has last-write-wins authority over a conflicting count.
		if result != nil && *result != value {
			return nil, fmt.Errorf("Compose scale and deploy.replicas must agree")
		}
		result = &value
	}
	return result, nil
}

// composeShutdown retains Compose's default grace period or an exactly representable override.
func composeShutdown(node *yaml.Node) (*model.Shutdown, error) {
	grace := 10 * time.Second
	// Compose's default is ten seconds; Hostlier's unrelated default must not replace it.
	if node != nil {
		var err error
		grace, err = time.ParseDuration(node.Value)
		// Subsecond and oversized durations cannot be represented by Hostlier graceSeconds.
		if node.Kind != yaml.ScalarNode || node.Tag != "!!str" || err != nil {
			return nil, fmt.Errorf("Compose stop_grace_period must be a literal duration")
		}
	}
	// No silent rounding or truncation of termination behavior is allowed.
	if grace < time.Second || grace > 600*time.Second || grace%time.Second != 0 {
		return nil, fmt.Errorf("Compose stop_grace_period must be whole seconds between 1s and 10m")
	}
	return &model.Shutdown{GraceSeconds: int(grace / time.Second)}, nil
}
