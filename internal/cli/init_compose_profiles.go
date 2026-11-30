package cli

import (
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// composeProfileServices applies opt-in profiles before any service-specific source file is read.
func composeProfileServices(services map[string]*yaml.Node, options composeInitOptions) (map[string]*yaml.Node, error) {
	profiles, err := composeServiceProfiles(services)
	// Invalid profile declarations are configuration errors even when inactive.
	if err != nil {
		return nil, err
	}
	enabled, err := composeEnabledProfiles(profiles, options)
	// Explicit service selection cannot enable an invented service or malformed profile.
	if err != nil {
		return nil, err
	}
	active := map[string]*yaml.Node{}
	// Unprofiled services always participate; selected profiles only add to that set.
	for name, node := range services {
		if composeProfileEnabled(profiles[name], enabled) { // Multiple profiles use OR semantics.
			active[name] = node
		}
	}
	// Never create an empty scaffold when every declared service is disabled.
	if len(active) == 0 {
		return nil, fmt.Errorf("No active Compose services; use --profile NAME, --profile '*' or --service NAME")
	}
	return active, nil
}

// composeServiceProfiles inspects only profile metadata without translating disabled workloads.
func composeServiceProfiles(services map[string]*yaml.Node) (map[string][]string, error) {
	result := map[string][]string{}
	// Service names remain original selectors throughout filtering.
	for name, node := range services {
		fields, err := composeMapping(node, "service", nil)
		// A service must still be a valid mapping to carry profile metadata.
		if err != nil {
			return nil, err
		}
		result[name], err = composeProfiles(fields["profiles"])
		// Invalid profile names cannot silently disable a service.
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}

// composeProfiles validates bounded literal names, leaving environment-based activation explicit.
func composeProfiles(node *yaml.Node) ([]string, error) {
	// Services without profile metadata are enabled by default.
	if node == nil {
		return nil, nil
	}
	// Profile activation is a list rather than an interpolated expression.
	if node.Kind != yaml.SequenceNode || len(node.Content) > 64 {
		return nil, fmt.Errorf("Compose profiles must be a list of at most 64 literal names")
	}
	result := []string{}
	// Validate every name before applying requested activation.
	for _, item := range node.Content {
		if item.Kind != yaml.ScalarNode || item.Tag != "!!str" || !composeProfileName(item.Value) { // Structured and wildcard declarations cannot name a profile.
			return nil, fmt.Errorf("Invalid Compose profile name")
		}
		result = append(result, item.Value)
	}
	return result, nil
}

// composeProfileName accepts Compose's portable literal profile syntax within a bounded input.
func composeProfileName(value string) bool {
	return len(value) <= 255 && regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`).MatchString(value)
}

// composeEnabledProfiles enables explicitly requested profiles and those of an explicitly selected service.
func composeEnabledProfiles(profiles map[string][]string, options composeInitOptions) (map[string]bool, error) {
	enabled := map[string]bool{}
	// Repeated options and comma-separated lists both preserve familiar Compose profile selection.
	for _, group := range options.Profiles {
		for _, name := range strings.Split(group, ",") { // Profile lists do not interpret shell environment variables.
			if name != "*" && !composeProfileName(name) { // A wildcard belongs only to an activation request.
				return nil, fmt.Errorf("Invalid --profile; use literal profile names or '*'")
			}
			enabled[name] = true
		}
	}
	// An explicit service starts its own profiles, but the caller still converts only its dependency graph.
	if options.Service != "" {
		names, ok := profiles[options.Service]
		if !ok { // Typos cannot select a profile-filtered fallback service.
			return nil, fmt.Errorf("Unknown app selection; choose an original Compose service name")
		}
		for _, name := range names { // Dependencies sharing a selected service's profile become eligible.
			enabled[name] = true
		}
	}
	return enabled, nil
}

// composeProfileEnabled preserves unprofiled services and uses OR semantics for explicit profile lists.
func composeProfileEnabled(profiles []string, enabled map[string]bool) bool {
	// The wildcard enables all profiled services without changing unprofiled defaults.
	if len(profiles) == 0 || enabled["*"] {
		return true
	}
	// A service needs only one enabled profile to participate.
	for _, name := range profiles {
		if enabled[name] { // Names are case-sensitive Compose identifiers.
			return true
		}
	}
	return false
}
