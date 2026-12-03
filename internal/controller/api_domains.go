package controller

import (
	"net/http"

	"hostlier/internal/config"
	"hostlier/internal/model"
	"hostlier/internal/store"
)

// apiDomains routes authenticated requests for authorized domain management.
func (c *Controller) apiDomains(r *http.Request, p []string, actor string) (any, error) {

	// Return the configured domain allowlist.
	if matches(r, p, "GET", 2, "") {
		domains, err := collectionValues[string](r.Context(), c.store, "domains", store.CollectionQuery{})
		return map[string]any{"domains": domains}, err
	}
	// Route additions through normalization and configuration persistence.
	if matches(r, p, "POST", 2, "") {
		return c.addDomain(r, p)
	}
	// Route removals through active-route validation.
	if matches(r, p, "DELETE", 3, "") {
		return c.removeDomain(r, p)
	}
	return endpointNotFound()
}

// addDomain normalizes and durably adds one or more domains atomically without duplicate entries.
func (c *Controller) addDomain(r *http.Request, p []string) (any, error) {
	var b domainRequest
	// Reject malformed JSON and unrecognized request fields before using caller input.
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	if b.Domain != "" && len(b.Domains) > 0 {
		return nil, model.Err("INVALID_REQUEST", "Provide either domain or domains, not both")
	}
	inputs := b.Domains
	if b.Domain != "" {
		inputs = []string{b.Domain}
	}
	if len(inputs) == 0 || len(inputs) > 100 {
		return nil, model.Err("INVALID_DOMAIN", "Provide between 1 and 100 domains")
	}
	existing := map[string]bool{}
	for _, d := range c.state.Domains {
		existing[d] = true
	}
	next := append([]string{}, c.state.Domains...)
	added := false
	// Normalize and validate every requested domain before mutating state.
	for _, raw := range inputs {
		domain, err := config.NormalizeDomain(raw)
		if err != nil {
			return nil, err
		}
		if existing[domain] {
			continue
		}
		existing[domain] = true
		next = append(next, domain)
		added = true
	}
	// Treat duplicate-only additions as successful reads without changing state.
	if !added {
		return map[string]any{"domains": c.state.Domains}, nil
	}
	// Commit all new domains atomically in a single validated config write.
	if err := c.setDomains(next); err != nil {
		return nil, err
	}
	return map[string]any{"domains": c.state.Domains}, nil
}

// removeDomain validates domain removal against active and accepted applications.
func (c *Controller) removeDomain(r *http.Request, p []string) (any, error) {
	// Reject unexpected payload fields on this bodyless action.
	if err := emptyBody(r); err != nil {
		return nil, err
	}
	target, err := config.NormalizeDomain(p[2])
	if err != nil {
		target = p[2]
	}
	domains := []string{}
	// Process the full allowlist before committing an authoritative domain update.
	for _, domain := range c.state.Domains {
		norm, normErr := config.NormalizeDomain(domain)
		if normErr != nil {
			norm = domain
		}
		// Retain every allowlisted domain except the requested removal.
		if norm != target {
			domains = append(domains, domain)
		}
	}
	// Commit only domain sets that remain valid for active and accepted routes.
	if err := c.setDomains(domains); err != nil {
		return nil, err
	}
	return map[string]any{"domains": domains}, nil
}

// domainRequest bounds the recognized JSON fields for this API action.
type domainRequest struct {
	Domain  string   `json:"domain,omitempty"`
	Domains []string `json:"domains,omitempty"`
}
