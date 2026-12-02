package config

import (
	"time"

	"hostlier/internal/model"
)

// validateIdlePolicy binds public HTTP demand to a single approved process.
func validateIdlePolicy(p model.Project) (model.Project, error) {
	// Ordinary deployments keep manual capacity ownership.
	if p.SleepAfter == "" {
		return p, nil
	}
	after, err := parseIdleDuration(p.SleepAfter, "sleepAfter")
	// Cap clock durations and avoid subsecond container churn.
	if err != nil {
		return p, err
	}
	// The path-aware gateway maps any valid public HTTP route to a single stateless service.
	if !idleRouteValid(p.Route) || !idleHTTP(p) || !idleWorkload(p) {
		return p, invalid("sleepAfter requires a single stateless HTTP service with one replica and no CPU autoscaler")
	}
	p.SleepAfter = after
	return p, nil
}

// parseIdleDuration validates and canonicalizes an idle scale-to-zero duration between 1s and 720h.
func parseIdleDuration(raw, field string) (string, error) {
	after, err := time.ParseDuration(raw)
	// Cap clock durations and avoid subsecond container churn.
	if err != nil || after < time.Second || after > 30*24*time.Hour {
		return "", invalid(field + " must be a duration between 1s and 720h")
	}
	return after.String(), nil
}

// idleHTTP accepts a single public listener whose backend speaks HTTP/1.
func idleHTTP(p model.Project) bool {
	return model.Public(p) && len(p.Endpoints) <= 1 && (p.Endpoint == nil || p.Endpoint.Protocol == "" || p.Endpoint.Protocol == "http")
}

// idleWorkload excludes other capacity owners, background workers and storage writers.
func idleWorkload(p model.Project) bool {
	return p.Workload != "worker" && len(p.Sidecars) == 0 && !model.HasVolumes(p) && model.DesiredReplicas(p) == 1 && p.Autoscaling == nil
}

// idleRouteValid accepts omitted routes as well as both root and path-based canonical HTTP routes.
func idleRouteValid(value string) bool {
	// Omitted routes acquire the ordinary app hostname during planning.
	if value == "" {
		return true
	}
	_, err := ParseRoute(value, nil, "")
	return err == nil
}
